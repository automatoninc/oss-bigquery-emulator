package server

import (
	"context"
	"net/http"
	"testing"

	"github.com/goccy/go-json"
	bigqueryv2 "google.golang.org/api/bigquery/v2"

	"github.com/goccy/bigquery-emulator/internal/connection"
	"github.com/goccy/bigquery-emulator/internal/metadata"
	"github.com/goccy/bigquery-emulator/types"
)

// A tables.insert that loaded the dataset before a datasets.patch committed keeps the patch.
func TestTablesInsertKeepsAPatchCommittedAfterItLoadedTheDataset(t *testing.T) {
	ctx := context.Background()
	bqServer, err := New(TempStorage)
	if err != nil {
		t.Fatal(err)
	}
	if err := bqServer.Load(StructSource(types.NewProject("test", types.NewDataset("raced")))); err != nil {
		t.Fatal(err)
	}
	testServer := bqServer.TestServer()
	t.Cleanup(func() {
		testServer.Close()
		_ = bqServer.Stop(ctx)
	})
	insertProject := loadProject(t, bqServer)
	patchProject := loadProject(t, bqServer)

	if _, err := (&datasetsPatchHandler{}).Handle(ctx, &datasetWriteRequest{
		server:     bqServer,
		project:    patchProject,
		dataset:    patchProject.Dataset("raced"),
		newDataset: &bigqueryv2.Dataset{Description: "patched"},
		sent:       map[string]json.RawMessage{"description": json.RawMessage(`"patched"`)},
		baseURL:    testServer.URL + "/bigquery/v2",
	}); err != nil {
		t.Fatal(err)
	}
	if _, serverErr := (&tablesInsertHandler{}).Handle(ctx, &tablesInsertRequest{
		server:  bqServer,
		project: insertProject,
		dataset: insertProject.Dataset("raced"),
		table: &bigqueryv2.Table{
			TableReference: &bigqueryv2.TableReference{ProjectId: "test", DatasetId: "raced", TableId: "inserted"},
			Schema:         &bigqueryv2.TableSchema{Fields: []*bigqueryv2.TableFieldSchema{{Name: "id", Type: "INTEGER"}}},
		},
	}); serverErr != nil {
		t.Fatal(serverErr)
	}

	stored, err := bqServer.metaRepo.FindDataset(ctx, "test", "raced")
	if err != nil {
		t.Fatal(err)
	}
	if stored.Content().Description != "patched" {
		t.Errorf("description after the insert = %q, want %q", stored.Content().Description, "patched")
	}
	if stored.Table("inserted") == nil {
		t.Error("the insert did not store the table")
	}
}

// A datasets.patch whose dataset is deleted after the request resolved it answers 404.
func TestDatasetsPatchOfADatasetDeletedAfterItLoadedIsNotFound(t *testing.T) {
	ctx := context.Background()
	bqServer, err := New(TempStorage)
	if err != nil {
		t.Fatal(err)
	}
	if err := bqServer.Load(StructSource(types.NewProject("test", types.NewDataset("raced")))); err != nil {
		t.Fatal(err)
	}
	testServer := bqServer.TestServer()
	t.Cleanup(func() {
		testServer.Close()
		_ = bqServer.Stop(ctx)
	})
	project := loadProject(t, bqServer)
	request := &datasetWriteRequest{
		server:     bqServer,
		project:    project,
		dataset:    project.Dataset("raced"),
		newDataset: &bigqueryv2.Dataset{Description: "patched"},
		sent:       map[string]json.RawMessage{"description": json.RawMessage(`"patched"`)},
		baseURL:    testServer.URL + "/bigquery/v2",
	}

	if err := storeInTransaction(ctx, bqServer, "test", "raced", func(tx *connection.Tx) error {
		return project.DeleteDataset(ctx, tx.Tx(), "raced")
	}); err != nil {
		t.Fatal(err)
	}

	_, err = request.write(ctx, func(current bigqueryv2.Dataset) bigqueryv2.Dataset {
		current.Description = "patched"
		return current
	})
	if err == nil {
		t.Fatal("a patch of a deleted dataset succeeded, want 404")
	}
	if status := asServerError(err).Status; status != http.StatusNotFound {
		t.Errorf("status of a patch of a deleted dataset = %d (%v), want 404", status, err)
	}
}

func loadProject(t *testing.T, bqServer *Server) *metadata.Project {
	t.Helper()
	project, err := bqServer.metaRepo.FindProject(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	return project
}
