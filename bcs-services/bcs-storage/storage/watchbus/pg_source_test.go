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
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/bk-bcs/bcs-common/pkg/odm/drivers"
	"github.com/rwynn/pgchangestream"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type fakeWatchSource struct {
	ch        chan *drivers.WatchEvent
	cancelled atomic.Bool
	gotTopic  string
	gotIgnore bool
}

func (f *fakeWatchSource) Watch(ctx context.Context, topic string, ignoreDelete bool) (chan *drivers.WatchEvent, error) {
	f.gotTopic = topic
	f.gotIgnore = ignoreDelete
	go func() {
		<-ctx.Done()
		f.cancelled.Store(true)
	}()
	return f.ch, nil
}

func TestEventBusWithWatchSourceLifecycle(t *testing.T) {
	src := &fakeWatchSource{
		ch: make(chan *drivers.WatchEvent, 4),
	}
	eb := NewEventBus(nil)
	eb.SetWatchSource(src)
	eb.SetIgnoreDelete(true)

	sub1 := make(chan *drivers.WatchEvent, 4)
	sub2 := make(chan *drivers.WatchEvent, 4)
	if err := eb.Subscribe("Pod", "u1", sub1); err != nil {
		t.Fatalf("subscribe u1 failed: %v", err)
	}
	if err := eb.Subscribe("Pod", "u2", sub2); err != nil {
		t.Fatalf("subscribe u2 failed: %v", err)
	}
	if src.gotTopic != "Pod" || !src.gotIgnore {
		t.Fatalf("unexpected watch args: topic=%q ignoreDelete=%v", src.gotTopic, src.gotIgnore)
	}

	src.ch <- &drivers.WatchEvent{
		Type:           drivers.EventAdd,
		DBName:         "dynamic",
		CollectionName: "Pod",
	}

	for _, ch := range []chan *drivers.WatchEvent{sub1, sub2} {
		select {
		case ev := <-ch:
			if ev.Type != drivers.EventAdd || ev.CollectionName != "Pod" {
				t.Fatalf("unexpected event: %+v", ev)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for event")
		}
	}

	if err := eb.Unsubscribe("Pod", "u1"); err != nil {
		t.Fatalf("unsubscribe u1 failed: %v", err)
	}
	if src.cancelled.Load() {
		t.Fatalf("listener cancelled while subscriber u2 is still active")
	}

	if err := eb.Unsubscribe("Pod", "u2"); err != nil {
		t.Fatalf("unsubscribe u2 failed: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !src.cancelled.Load() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !src.cancelled.Load() {
		t.Fatalf("expected listener context to be cancelled after last subscriber unsubscribed")
	}
}

func TestConvertPGEvent(t *testing.T) {
	oid := pgchangestream.ObjectID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}

	insertEv, err := convertPGEvent(pgchangestream.Event{
		OperationType: pgchangestream.Insert,
		Namespace:     pgchangestream.Namespace{Database: "dynamic", Collection: "Pod"},
		FullDocument: pgchangestream.Document{
			"_id":       oid,
			"clusterId": "BCS-K8S-00001",
			"nested":    pgchangestream.Document{"name": "demo"},
		},
		ClusterTime: pgchangestream.Timestamp{T: 1700000000, I: 1},
	}, "dynamic", "Pod")
	if err != nil {
		t.Fatalf("convert insert failed: %v", err)
	}
	if insertEv.Type != drivers.EventAdd || insertEv.DBName != "dynamic" || insertEv.CollectionName != "Pod" {
		t.Fatalf("unexpected insert event metadata: %+v", insertEv)
	}
	if _, ok := insertEv.Data["_id"].(primitive.ObjectID); !ok {
		t.Fatalf("expected primitive.ObjectID, got %T", insertEv.Data["_id"])
	}
	if insertEv.Data["clusterId"] != "BCS-K8S-00001" {
		t.Fatalf("unexpected clusterId: %v", insertEv.Data["clusterId"])
	}

	updateEv, err := convertPGEvent(pgchangestream.Event{
		OperationType: pgchangestream.Update,
		Namespace:     pgchangestream.Namespace{Database: "dynamic", Collection: "Pod"},
		FullDocument:  pgchangestream.Document{"clusterId": "BCS-K8S-00001", "isDeleted": true},
		UpdateDescription: &pgchangestream.UpdateDescription{
			UpdatedFields: pgchangestream.Document{"isDeleted": true},
			RemovedFields: []string{"oldField"},
		},
	}, "dynamic", "Pod")
	if err != nil {
		t.Fatalf("convert update failed: %v", err)
	}
	if updateEv.Type != drivers.EventUpdate || updateEv.UpdatedFields["isDeleted"] != true || len(updateEv.RemovedFields) != 1 {
		t.Fatalf("unexpected update event: %+v", updateEv)
	}

	deleteEv, err := convertPGEvent(pgchangestream.Event{
		OperationType:            pgchangestream.Delete,
		Namespace:                pgchangestream.Namespace{Database: "event", Collection: "event_BCS-K8S-00001"},
		FullDocumentBeforeChange: pgchangestream.Document{"clusterId": "BCS-K8S-00001", "resourceName": "pod-1"},
	}, "event", "event_BCS-K8S-00001")
	if err != nil {
		t.Fatalf("convert delete failed: %v", err)
	}
	if deleteEv.Type != drivers.EventDelete || deleteEv.Data["resourceName"] != "pod-1" {
		t.Fatalf("unexpected delete event: %+v", deleteEv)
	}

	invEv, err := convertPGEvent(pgchangestream.Event{
		OperationType: pgchangestream.Invalidate,
	}, "dynamic", "Pod")
	if err != nil {
		t.Fatalf("convert invalidate failed: %v", err)
	}
	if invEv.Type != drivers.EventError {
		t.Fatalf("expected EventError on invalidate, got %v", invEv.Type)
	}
}

func TestPGWatchPipeline(t *testing.T) {
	if got := pgWatchPipeline(false); len(got) != 0 {
		t.Fatalf("unexpected filter: %#v", got)
	}
	want := pgchangestream.Pipeline{
		{{Key: "$match", Value: pgchangestream.Document{"operationType": pgchangestream.Document{"$ne": "delete"}}}},
	}
	if got := pgWatchPipeline(true); !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected delete filter: %#v", got)
	}
}

func TestPGReplaceNestedValues(t *testing.T) {
	ev, err := convertPGEvent(pgchangestream.Event{
		OperationType: pgchangestream.Replace,
		FullDocument: pgchangestream.Document{
			"items": []any{pgchangestream.Document{"at": pgchangestream.DateTime(123)},
				map[string]any{"ts": pgchangestream.Timestamp{T: 42, I: 2}}},
		},
	}, "dynamic", "Pod")
	if err != nil {
		t.Fatal(err)
	}
	if ev.Type != drivers.EventUpdate || ev.DBName != "dynamic" || ev.CollectionName != "Pod" {
		t.Fatalf("unexpected replace metadata: %+v", ev)
	}
	want := []any{map[string]any{"at": primitive.DateTime(123)}, map[string]any{"ts": primitive.Timestamp{T: 42, I: 2}}}
	if !reflect.DeepEqual(ev.Data["items"], want) {
		t.Fatalf("nested fields changed type or value: %#v", ev.Data)
	}
}

func TestPGDeleteFallback(t *testing.T) {
	oid := pgchangestream.ObjectID{1, 2, 3}
	before := pgchangestream.Document{"clusterId": "before"}
	current := pgchangestream.Document{"clusterId": "current"}
	for _, tc := range []struct {
		before, current pgchangestream.Document
		field           string
		want            any
	}{
		{before, current, "clusterId", "before"},
		{nil, current, "clusterId", "current"},
		{nil, nil, "_id", primitive.ObjectID(oid)},
	} {
		input := pgchangestream.Event{
			OperationType:            pgchangestream.Delete,
			Namespace:                pgchangestream.Namespace{Database: "actual", Collection: "Pod"},
			FullDocumentBeforeChange: tc.before,
			FullDocument:             tc.current,
			DocumentKey:              pgchangestream.Document{"_id": oid},
		}
		ev, err := convertPGEvent(input, "fallback", "Other")
		if err != nil {
			t.Fatal(err)
		}
		if ev.Type != drivers.EventDelete || ev.DBName != "actual" || ev.CollectionName != "Pod" || ev.Data[tc.field] != tc.want {
			t.Fatalf("expected %s=%v, got %+v", tc.field, tc.want, ev)
		}
	}
}
