package server_test

import (
	"context"
	"fmt"
	"net/url"
	"testing"
	"time"

	"cloud.google.com/go/bigquery"
	"github.com/fsouza/fake-gcs-server/fakestorage"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"

	"github.com/goccy/bigquery-emulator/server"
	"github.com/goccy/bigquery-emulator/types"
)

// An external table over a prefix with no objects yet is an empty table, as it is in BigQuery.
func TestExternalTableWithNoObjects(t *testing.T) {
	const (
		projectID  = "test"
		datasetID  = "dataset1"
		tableID    = "ext_empty"
		bucketName = "ext-bucket"
		publicHost = "127.0.0.1"
	)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	storageServer, err := fakestorage.NewServerWithOptions(fakestorage.Options{
		InitialObjects: []fakestorage.Object{
			{ObjectAttrs: fakestorage.ObjectAttrs{BucketName: bucketName, Name: "other/readme.txt"}, Content: []byte("x")},
		},
		PublicHost: publicHost,
		Scheme:     "http",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer storageServer.Stop()
	u, err := url.Parse(storageServer.URL())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("STORAGE_EMULATOR_HOST", fmt.Sprintf("http://%s:%s", publicHost, u.Port()))

	bqServer, err := server.New(server.TempStorage)
	if err != nil {
		t.Fatal(err)
	}
	if err := bqServer.Load(server.StructSource(
		types.NewProject(projectID, types.NewDataset(datasetID)),
	)); err != nil {
		t.Fatal(err)
	}
	testServer := bqServer.TestServer()
	defer func() {
		testServer.Close()
		bqServer.Stop(ctx)
	}()
	client, err := bigquery.NewClient(ctx, projectID,
		option.WithEndpoint(testServer.URL), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	table := client.Dataset(datasetID).Table(tableID)
	if err := table.Create(ctx, &bigquery.TableMetadata{
		Schema: bigquery.Schema{
			{Name: "id", Type: bigquery.IntegerFieldType},
			{Name: "name", Type: bigquery.StringFieldType},
		},
		ExternalDataConfig: &bigquery.ExternalDataConfig{
			SourceFormat: bigquery.CSV,
			SourceURIs:   []string{fmt.Sprintf("gs://%s/tenant_id=1/*", bucketName)},
		},
	}); err != nil {
		t.Fatalf("create external table over an empty prefix: %+v", err)
	}

	it, err := client.Query(fmt.Sprintf("SELECT id, name FROM %s.%s", datasetID, tableID)).Read(ctx)
	if err != nil {
		t.Fatalf("query the empty external table: %+v", err)
	}
	var row []bigquery.Value
	if err := it.Next(&row); err != iterator.Done {
		t.Fatalf("expected no rows, got %v (err %v)", row, err)
	}

	md, err := table.Metadata(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if md.ExternalDataConfig == nil {
		t.Fatal("external data configuration did not round-trip on tables.get")
	}
}

// Only a source that exists and holds no objects is an empty table. A bucket that does not exist stays an error.
func TestExternalTableOverAMissingBucketIsRejected(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	storageServer, err := fakestorage.NewServerWithOptions(fakestorage.Options{
		InitialObjects: []fakestorage.Object{
			{ObjectAttrs: fakestorage.ObjectAttrs{BucketName: "other-bucket", Name: "x"}, Content: []byte("x")},
		},
		PublicHost: "127.0.0.1",
		Scheme:     "http",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer storageServer.Stop()
	u, err := url.Parse(storageServer.URL())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("STORAGE_EMULATOR_HOST", fmt.Sprintf("http://127.0.0.1:%s", u.Port()))

	bqServer, err := server.New(server.TempStorage)
	if err != nil {
		t.Fatal(err)
	}
	if err := bqServer.Load(server.StructSource(types.NewProject("test", types.NewDataset("dataset1")))); err != nil {
		t.Fatal(err)
	}
	testServer := bqServer.TestServer()
	defer func() {
		testServer.Close()
		bqServer.Stop(ctx)
	}()
	client, err := bigquery.NewClient(ctx, "test", option.WithEndpoint(testServer.URL), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	err = client.Dataset("dataset1").Table("missing").Create(ctx, &bigquery.TableMetadata{
		Schema: bigquery.Schema{{Name: "id", Type: bigquery.IntegerFieldType}},
		ExternalDataConfig: &bigquery.ExternalDataConfig{
			SourceFormat: bigquery.CSV,
			SourceURIs:   []string{"gs://no-such-bucket/prefix/*"},
		},
	})
	if err == nil {
		t.Fatal("an external table over a bucket that does not exist was accepted")
	}
}
