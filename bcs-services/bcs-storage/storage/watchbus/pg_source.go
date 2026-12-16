/*
 * Tencent is pleased to support the open source community by making Blueking Container Service available.
 * Copyright (C) 2019 THL A29 Limited, a Tencent company. All rights reserved.
 * Licensed under the MIT License (the "License"); you may not use this file except
 * in compliance with the License. You may obtain a copy of the License at
 * http://opensource.org/licenses/MIT
 * Unless required by applicable law or agreed to in writing, software distributed under
 * the License is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND,
 * either express or implied. See the License for the specific language governing permissions and
 * limitations under the License.
 */

package watchbus

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/Tencent/bk-bcs/bcs-common/common/blog"
	"github.com/Tencent/bk-bcs/bcs-common/pkg/odm/drivers"
	"github.com/Tencent/bk-bcs/bcs-common/pkg/odm/operator"
	"github.com/jackc/pgx/v5"
	"github.com/rwynn/pgchangestream"
	"github.com/rwynn/pgchangestream/mongov1"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

const (
	defaultPGSlotPrefix  = "bcs_storage"
	defaultPGPublication = "bcs_storage_pub"
	pgControlTimeout     = 10 * time.Second
)

// PGWatchConfig configures the PostgreSQL logical replication change stream source
// used to replace MongoDB Change Streams when running on DocumentDB + PostgreSQL.
type PGWatchConfig struct {
	URL         string
	Database    string
	SlotPrefix  string
	Publication string
	DocumentDB  bool
	AutoPrepare bool
	TLSMode     string
	RootCert    string
	Cert        string
	Key         string
}

// PGWatchSource implements WatchSource backed by pgchangestream.
type PGWatchSource struct {
	cfg        PGWatchConfig
	client     *pgchangestream.Client
	instanceID string
	slotSeq    uint64
}

// NewPGWatchSource creates and connects a PGWatchSource.
func NewPGWatchSource(ctx context.Context, cfg PGWatchConfig) (*PGWatchSource, error) {
	if cfg.URL == "" {
		return nil, fmt.Errorf("pg watch url is required")
	}
	if cfg.Database == "" {
		return nil, fmt.Errorf("pg watch database is required")
	}
	if cfg.SlotPrefix == "" {
		cfg.SlotPrefix = defaultPGSlotPrefix
	}
	if cfg.Publication == "" {
		cfg.Publication = defaultPGPublication
	}

	sdkCfg := pgchangestream.Config{
		DSN:         cfg.URL,
		Slot:        cfg.SlotPrefix,
		Publication: cfg.Publication,
		DocumentDB:  cfg.DocumentDB,
	}
	if cfg.TLSMode != "" || cfg.RootCert != "" || cfg.Cert != "" || cfg.Key != "" {
		sdkCfg.TLS = &pgchangestream.TLSConfig{
			Mode:     pgchangestream.TLSMode(cfg.TLSMode),
			RootCert: cfg.RootCert,
			Cert:     cfg.Cert,
			Key:      cfg.Key,
		}
	}

	client, err := pgchangestream.ConnectConfig(ctx, sdkCfg)
	if err != nil {
		return nil, fmt.Errorf("connect pgchangestream failed: %w", err)
	}

	return &PGWatchSource{
		cfg:        cfg,
		client:     client,
		instanceID: randomShortID(),
	}, nil
}

// Watch starts a PostgreSQL logical replication change stream for the given collection (topic)
// and emits standard drivers.WatchEvent values until ctx is cancelled or an error occurs.
func (s *PGWatchSource) Watch(ctx context.Context, topic string, ignoreDelete bool) (chan *drivers.WatchEvent, error) {
	if s.cfg.AutoPrepare && s.cfg.DocumentDB {
		prepCtx, cancel := context.WithTimeout(ctx, pgControlTimeout)
		err := s.prepareDocumentDBTopic(prepCtx, topic)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("prepare documentdb topic %s.%s failed: %w", s.cfg.Database, topic, err)
		}
	}

	slotName := s.nextSlotName(topic)
	watchOpts := []pgchangestream.WatchOption{
		pgchangestream.WithSlot(slotName),
		pgchangestream.WithAutoCreateSlot(true),
		pgchangestream.WithAutoAck(true),
		// Older Store.Put inserts could include a timestamp under an empty BSON key.
		pgchangestream.WithAllowEmptyFieldName(s.cfg.DocumentDB),
		pgchangestream.WithFullDocument(pgchangestream.UpdateLookup),
		pgchangestream.WithFullDocumentBeforeChange(pgchangestream.WhenAvailable),
		pgchangestream.WithInvalidateOnError(true),
	}

	pipeline := pgWatchPipeline(ignoreDelete)
	cs, err := s.client.Database(s.cfg.Database).Collection(topic).Watch(ctx, pipeline, watchOpts...)
	if err != nil {
		s.dropSlotBestEffort(slotName)
		return nil, fmt.Errorf("pgchangestream watch %s.%s failed: %w", s.cfg.Database, topic, err)
	}

	eventCh := make(chan *drivers.WatchEvent, 100)
	go func() {
		defer func() {
			closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = cs.Close(closeCtx)
			cancel()
			s.dropSlotBestEffort(slotName)
		}()

		errEvent := &drivers.WatchEvent{
			Type:           drivers.EventError,
			DBName:         s.cfg.Database,
			CollectionName: topic,
		}
		closeEvent := &drivers.WatchEvent{
			Type:           drivers.EventClose,
			DBName:         s.cfg.Database,
			CollectionName: topic,
		}

		for cs.Next(ctx) {
			var ev pgchangestream.Event
			if err := cs.Decode(&ev); err != nil {
				blog.Errorf("pgchangestream decode %s.%s failed: %v", s.cfg.Database, topic, err)
				sendTerminalEvent(eventCh, errEvent)
				return
			}
			if ignoreDelete && ev.OperationType == pgchangestream.Delete {
				continue
			}
			watchEv, err := convertPGEvent(ev, s.cfg.Database, topic)
			if err != nil {
				blog.Errorf("pgchangestream convert event %s.%s failed: %v", s.cfg.Database, topic, err)
				sendTerminalEvent(eventCh, errEvent)
				return
			}
			select {
			case eventCh <- watchEv:
			case <-ctx.Done():
				sendTerminalEvent(eventCh, closeEvent)
				return
			}
			if watchEv.Type == drivers.EventError || watchEv.Type == drivers.EventClose {
				return
			}
		}

		if ctx.Err() != nil {
			sendTerminalEvent(eventCh, closeEvent)
			return
		}
		if err := cs.Err(); err != nil {
			blog.Errorf("pgchangestream loop %s.%s exited with err: %v", s.cfg.Database, topic, err)
		}
		sendTerminalEvent(eventCh, errEvent)
	}()

	return eventCh, nil
}

func sendTerminalEvent(ch chan *drivers.WatchEvent, ev *drivers.WatchEvent) {
	select {
	case ch <- ev:
	default:
	}
}

func (s *PGWatchSource) nextSlotName(topic string) string {
	seq := atomic.AddUint64(&s.slotSeq, 1)
	suffix := fmt.Sprintf("%s_%s_%s_%d", s.cfg.Database, topic, s.instanceID, seq)
	return pgchangestream.SlotName(s.cfg.SlotPrefix, suffix)
}

func (s *PGWatchSource) connectControl(ctx context.Context) (*pgx.Conn, error) {
	connCfg, err := pgx.ParseConfig(s.cfg.URL)
	if err != nil {
		return nil, err
	}
	return pgx.ConnectConfig(ctx, connCfg)
}

// prepareDocumentDBTopic ensures the publication exists and the backing DocumentDB
// physical table has REPLICA IDENTITY FULL enabled before Watch starts.
func (s *PGWatchSource) prepareDocumentDBTopic(ctx context.Context, topic string) error {
	conn, err := s.connectControl(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()

	// 1. Ensure publication exists (cover all tables in documentdb_data so new collections work automatically).
	var pubExists bool
	if err = conn.QueryRow(ctx,
		"SELECT EXISTS (SELECT 1 FROM pg_publication WHERE pubname = $1)",
		s.cfg.Publication).Scan(&pubExists); err != nil {
		return fmt.Errorf("check publication %s: %w", s.cfg.Publication, err)
	}
	if !pubExists {
		pubIdent := pgx.Identifier{s.cfg.Publication}.Sanitize()
		if _, err = conn.Exec(ctx, fmt.Sprintf("CREATE PUBLICATION %s FOR TABLES IN SCHEMA documentdb_data", pubIdent)); err != nil {
			// Fallback to FOR ALL TABLES if schema publication is unsupported on older PG.
			if _, fallbackErr := conn.Exec(ctx, fmt.Sprintf("CREATE PUBLICATION %s FOR ALL TABLES", pubIdent)); fallbackErr != nil {
				return fmt.Errorf("create publication %s: %w (fallback: %v)", s.cfg.Publication, err, fallbackErr)
			}
		}
		blog.Infof("pgchangestream auto-created publication %s", s.cfg.Publication)
	}

	// 2. Resolve physical table name in documentdb_data.
	var collectionID int64
	err = conn.QueryRow(ctx,
		`SELECT collection_id FROM documentdb_api_catalog.collections
		 WHERE database_name = $1 AND collection_name = $2`,
		s.cfg.Database, topic).Scan(&collectionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("collection %s.%s does not exist in documentdb_api_catalog.collections yet", s.cfg.Database, topic)
	}
	if err != nil {
		return fmt.Errorf("resolve documentdb collection %s.%s: %w", s.cfg.Database, topic, err)
	}

	tableName := fmt.Sprintf("documents_%d", collectionID)

	// 3. Ensure table is covered by publication when publication is not FOR ALL TABLES / schema-wide.
	var published bool
	if err = conn.QueryRow(ctx,
		`SELECT EXISTS (
			SELECT 1 FROM pg_publication_tables
			WHERE pubname = $1 AND schemaname = 'documentdb_data' AND tablename = $2
		)`, s.cfg.Publication, tableName).Scan(&published); err != nil {
		return fmt.Errorf("check publication table %s: %w", tableName, err)
	}
	if !published {
		pubIdent := pgx.Identifier{s.cfg.Publication}.Sanitize()
		tblIdent := pgx.Identifier{"documentdb_data", tableName}.Sanitize()
		if _, err = conn.Exec(ctx, fmt.Sprintf("ALTER PUBLICATION %s ADD TABLE %s", pubIdent, tblIdent)); err != nil {
			return fmt.Errorf("add table %s to publication %s: %w", tableName, s.cfg.Publication, err)
		}
		blog.Infof("pgchangestream added table documentdb_data.%s (%s.%s) to publication %s",
			tableName, s.cfg.Database, topic, s.cfg.Publication)
	}

	// 4. Ensure REPLICA IDENTITY FULL so updateDescription diff and delete before-image work.
	var replIdent byte
	if err = conn.QueryRow(ctx,
		`SELECT c.relreplident
		 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = 'documentdb_data' AND c.relname = $1`,
		tableName).Scan(&replIdent); err != nil {
		return fmt.Errorf("check replica identity for %s: %w", tableName, err)
	}
	if replIdent != 'f' {
		tblIdent := pgx.Identifier{"documentdb_data", tableName}.Sanitize()
		if _, err = conn.Exec(ctx, fmt.Sprintf("ALTER TABLE %s REPLICA IDENTITY FULL", tblIdent)); err != nil {
			return fmt.Errorf("set REPLICA IDENTITY FULL on %s: %w", tableName, err)
		}
		blog.Infof("pgchangestream enabled REPLICA IDENTITY FULL on documentdb_data.%s (%s.%s)",
			tableName, s.cfg.Database, topic)
	}

	return nil
}

func (s *PGWatchSource) dropSlotBestEffort(slotName string) {
	if slotName == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := s.connectControl(ctx)
	if err != nil {
		blog.Warnf("pgchangestream drop slot %s connect failed: %v", slotName, err)
		return
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err = conn.Exec(ctx,
		"SELECT pg_drop_replication_slot($1) FROM pg_replication_slots WHERE slot_name = $1",
		slotName); err != nil {
		blog.Warnf("pgchangestream drop slot %s failed: %v", slotName, err)
	}
}

func pgWatchPipeline(ignoreDelete bool) pgchangestream.Pipeline {
	if !ignoreDelete {
		return nil
	}
	return mongov1.FromPipeline(mongo.Pipeline{
		{{Key: "$match", Value: bson.M{"operationType": bson.M{"$ne": string(pgchangestream.Delete)}}}},
	})
}

func convertPGEvent(ev pgchangestream.Event, fallbackDB, fallbackColl string) (*drivers.WatchEvent, error) {
	event := &drivers.WatchEvent{
		DBName:         ev.Namespace.Database,
		CollectionName: ev.Namespace.Collection,
	}
	if event.DBName == "" {
		event.DBName = fallbackDB
	}
	if event.CollectionName == "" {
		event.CollectionName = fallbackColl
	}
	if ev.ClusterTime.T > 0 {
		event.ClusterTime = time.Unix(int64(ev.ClusterTime.T), 0)
	}

	doc := ev.FullDocument
	switch ev.OperationType {
	case pgchangestream.Insert:
		event.Type = drivers.EventAdd
	case pgchangestream.Update, pgchangestream.Replace:
		event.Type = drivers.EventUpdate
		if ev.OperationType == pgchangestream.Update && ev.UpdateDescription != nil {
			event.UpdatedFields = normalizeDocument(ev.UpdateDescription.UpdatedFields)
			event.RemovedFields = ev.UpdateDescription.RemovedFields
		}
	case pgchangestream.Delete:
		event.Type = drivers.EventDelete
		// Prefer the pre-image so downstream filters can still match cluster and tenant fields.
		if len(ev.FullDocumentBeforeChange) > 0 {
			doc = ev.FullDocumentBeforeChange
		} else if len(doc) == 0 {
			doc = ev.DocumentKey
		}
	case pgchangestream.Invalidate, pgchangestream.Drop, pgchangestream.DropDatabase, pgchangestream.Rename:
		event.Type = drivers.EventError
		return event, nil
	default:
		return nil, fmt.Errorf("unsupported pgchangestream operation type %q", ev.OperationType)
	}
	event.Data = normalizeDocument(doc)
	return event, nil
}

func normalizeDocument(doc pgchangestream.Document) operator.M {
	if doc == nil {
		return nil
	}
	return normalizeMap(doc)
}

// Keep plain maps and slices for watchMatch, which compares concrete types with reflect.DeepEqual.
func normalizeMap(doc map[string]any) map[string]any {
	out := make(map[string]any, len(doc))
	for k, v := range doc {
		out[k] = watchValue(v)
	}
	return out
}

func watchValue(v any) any {
	switch val := v.(type) {
	case pgchangestream.Document:
		return normalizeMap(val)
	case map[string]any:
		return normalizeMap(val)
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = watchValue(item)
		}
		return out
	default:
		return mongov1.Value(v)
	}
}

func randomShortID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano()&0xffffffff)
	}
	return hex.EncodeToString(b[:])
}
