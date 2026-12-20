package server

import (
	"context"
	"fmt"
	"net/url"
	"testing"

	"github.com/fsouza/fake-gcs-server/fakestorage"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	bigqueryv2 "google.golang.org/api/bigquery/v2"

	"github.com/goccy/bigquery-emulator/internal/logger"
	"github.com/goccy/bigquery-emulator/types"
)

// An external table whose source URIs match no object logs a warning, so an operator can tell a misspelled prefix
// from an empty source.
func TestExternalTableOverAnEmptySourceLogsAWarning(t *testing.T) {
	storageServer, err := fakestorage.NewServerWithOptions(fakestorage.Options{
		InitialObjects: []fakestorage.Object{
			{ObjectAttrs: fakestorage.ObjectAttrs{BucketName: "ext-bucket", Name: "other/readme.txt"}, Content: []byte("x")},
		},
		PublicHost: "127.0.0.1",
		Scheme:     "http",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(storageServer.Stop)
	u, err := url.Parse(storageServer.URL())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("STORAGE_EMULATOR_HOST", fmt.Sprintf("http://127.0.0.1:%s", u.Port()))

	bqServer, err := New(TempStorage)
	if err != nil {
		t.Fatal(err)
	}
	if err := bqServer.Load(StructSource(types.NewProject("test", types.NewDataset("dataset1")))); err != nil {
		t.Fatal(err)
	}
	testServer := bqServer.TestServer()
	t.Cleanup(func() {
		testServer.Close()
		_ = bqServer.Stop(context.Background())
	})
	core, logs := observer.New(zapcore.WarnLevel)
	ctx := logger.WithLogger(context.Background(), zap.New(core))
	project := loadProject(t, bqServer)

	if _, serverErr := (&tablesInsertHandler{}).Handle(ctx, &tablesInsertRequest{
		server:  bqServer,
		project: project,
		dataset: project.Dataset("dataset1"),
		table: &bigqueryv2.Table{
			TableReference: &bigqueryv2.TableReference{ProjectId: "test", DatasetId: "dataset1", TableId: "empty"},
			Schema:         &bigqueryv2.TableSchema{Fields: []*bigqueryv2.TableFieldSchema{{Name: "id", Type: "INTEGER"}}},
			ExternalDataConfiguration: &bigqueryv2.ExternalDataConfiguration{
				SourceFormat: "CSV",
				SourceUris:   []string{"gs://ext-bucket/none/*"},
			},
		},
	}); serverErr != nil {
		t.Fatal(serverErr)
	}

	if logs.Len() != 1 {
		t.Fatalf("warnings logged = %d, want 1: %v", logs.Len(), logs.All())
	}
	if got := logs.All()[0].ContextMap()["sourceUris"]; got == nil {
		t.Errorf("the warning does not name the source URIs: %v", logs.All()[0].ContextMap())
	}
}

// The cleanup of a partial backing table still drops the table when the request context is already canceled.
func TestDropPartialBackingTableSurvivesACanceledRequest(t *testing.T) {
	bqServer, err := New(TempStorage)
	if err != nil {
		t.Fatal(err)
	}
	if err := bqServer.Load(StructSource(types.NewProject("test", types.NewDataset("dataset1")))); err != nil {
		t.Fatal(err)
	}
	testServer := bqServer.TestServer()
	t.Cleanup(func() {
		testServer.Close()
		_ = bqServer.Stop(context.Background())
	})
	project := loadProject(t, bqServer)
	if _, serverErr := (&tablesInsertHandler{}).Handle(context.Background(), &tablesInsertRequest{
		server:  bqServer,
		project: project,
		dataset: project.Dataset("dataset1"),
		table: &bigqueryv2.Table{
			TableReference: &bigqueryv2.TableReference{ProjectId: "test", DatasetId: "dataset1", TableId: "partial"},
			Schema:         &bigqueryv2.TableSchema{Fields: []*bigqueryv2.TableFieldSchema{{Name: "id", Type: "INTEGER"}}},
		},
	}); serverErr != nil {
		t.Fatal(serverErr)
	}
	project = loadProject(t, bqServer)
	dataset := project.Dataset("dataset1")
	if dataset.Table("partial") == nil {
		t.Fatal("the table was not created")
	}

	canceled, cancel := context.WithCancel(logger.WithLogger(context.Background(), zap.NewNop()))
	cancel()
	(&tablesInsertHandler{}).dropPartialBackingTable(canceled, &tablesInsertRequest{
		server: bqServer, project: project, dataset: dataset,
	}, "partial")

	if loadProject(t, bqServer).Dataset("dataset1").Table("partial") != nil {
		t.Error("the partial backing table survived a canceled request")
	}
}

// A load that the store rolls back leaves no table in the dataset, and the cleanup that follows has nothing to drop, so
// it logs no warning.
func TestRolledBackExternalTableLeavesNoTableAndNoWarning(t *testing.T) {
	storageServer, err := fakestorage.NewServerWithOptions(fakestorage.Options{
		InitialObjects: []fakestorage.Object{
			{ObjectAttrs: fakestorage.ObjectAttrs{BucketName: "ext-bucket", Name: "data/rows.csv"}, Content: []byte("1\n")},
		},
		PublicHost: "127.0.0.1",
		Scheme:     "http",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(storageServer.Stop)
	u, err := url.Parse(storageServer.URL())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("STORAGE_EMULATOR_HOST", fmt.Sprintf("http://127.0.0.1:%s", u.Port()))

	bqServer, err := New(TempStorage)
	if err != nil {
		t.Fatal(err)
	}
	if err := bqServer.Load(StructSource(types.NewProject("test", types.NewDataset("dataset1")))); err != nil {
		t.Fatal(err)
	}
	testServer := bqServer.TestServer()
	t.Cleanup(func() {
		testServer.Close()
		_ = bqServer.Stop(context.Background())
	})
	core, logs := observer.New(zapcore.WarnLevel)
	ctx := logger.WithLogger(context.Background(), zap.New(core))
	project := loadProject(t, bqServer)
	dataset := project.Dataset("dataset1")

	_, serverErr := (&tablesInsertHandler{}).Handle(ctx, &tablesInsertRequest{
		server:  bqServer,
		project: project,
		dataset: dataset,
		table: &bigqueryv2.Table{
			TableReference: &bigqueryv2.TableReference{ProjectId: "test", DatasetId: "dataset1", TableId: "rolledback"},
			Schema:         &bigqueryv2.TableSchema{Fields: []*bigqueryv2.TableFieldSchema{{Name: "bad`name", Type: "INTEGER"}}},
			ExternalDataConfiguration: &bigqueryv2.ExternalDataConfiguration{
				SourceFormat: "CSV",
				SourceUris:   []string{"gs://ext-bucket/data/rows.csv"},
			},
		},
	})

	if serverErr == nil || serverErr.Status != 400 {
		t.Fatalf("error = %v, want a 400", serverErr)
	}
	if dataset.Table("rolledback") != nil {
		t.Error("the rolled-back table is still in the dataset")
	}
	if logs.Len() != 0 {
		t.Errorf("warnings logged = %v, want none", logs.All())
	}
}
