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

package lib

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/bk-bcs/bcs-common/pkg/odm/drivers"
	"github.com/Tencent/bk-bcs/bcs-common/pkg/odm/operator"
)

type fakePutDB struct {
	drivers.DB
	table *fakePutTable
}

func (f *fakePutDB) DataBase() string {
	return "event"
}

func (f *fakePutDB) HasTable(_ context.Context, _ string) (bool, error) {
	return true, nil
}

func (f *fakePutDB) Table(_ string) drivers.Table {
	return f.table
}

type fakePutTable struct {
	drivers.Table
	inserted []interface{}
}

func (f *fakePutTable) HasIndex(_ context.Context, _ string) (bool, error) {
	return true, nil
}

func (f *fakePutTable) Insert(_ context.Context, docs []interface{}) (int, error) {
	f.inserted = append(f.inserted, docs...)
	return len(docs), nil
}

func TestStorePutInsertCreateTimeKey(t *testing.T) {
	t.Run("empty CreateTimeKey does not insert empty field name", func(t *testing.T) {
		tbl := &fakePutTable{}
		store := NewStore(&fakePutDB{table: tbl}, nil)

		doc := operator.M{
			"clusterId":  "BCS-K8S-00000",
			"createTime": time.Now(),
		}
		err := store.Put(context.Background(), "event_BCS-K8S-00000", doc, &StorePutOption{
			UniqueKey: []string{"clusterId", "eventTime"},
		})
		if err != nil {
			t.Fatalf("Store.Put failed: %v", err)
		}
		if len(tbl.inserted) != 1 {
			t.Fatalf("expected 1 inserted doc, got %d", len(tbl.inserted))
		}
		inserted, ok := tbl.inserted[0].(operator.M)
		if !ok {
			t.Fatalf("expected operator.M, got %T", tbl.inserted[0])
		}
		if _, exists := inserted[""]; exists {
			t.Fatalf("inserted doc must not contain empty-string key, got: %+v", inserted)
		}
		if flag, ok := inserted[databaseFieldNameForDeletionFlag].(bool); !ok || flag {
			t.Fatalf("expected %s=false, got %v", databaseFieldNameForDeletionFlag, inserted[databaseFieldNameForDeletionFlag])
		}
	})

	t.Run("non-empty CreateTimeKey sets createTime field", func(t *testing.T) {
		tbl := &fakePutTable{}
		store := NewStore(&fakePutDB{table: tbl}, nil)

		doc := operator.M{
			"clusterId": "BCS-K8S-00000",
		}
		err := store.Put(context.Background(), "alarm", doc, &StorePutOption{
			CreateTimeKey: "createTime",
		})
		if err != nil {
			t.Fatalf("Store.Put failed: %v", err)
		}
		if len(tbl.inserted) != 1 {
			t.Fatalf("expected 1 inserted doc, got %d", len(tbl.inserted))
		}
		inserted, ok := tbl.inserted[0].(operator.M)
		if !ok {
			t.Fatalf("expected operator.M, got %T", tbl.inserted[0])
		}
		if _, exists := inserted[""]; exists {
			t.Fatalf("inserted doc must not contain empty-string key, got: %+v", inserted)
		}
		if _, ok := inserted["createTime"].(time.Time); !ok {
			t.Fatalf("expected createTime to be time.Time, got %T", inserted["createTime"])
		}
	})
}
