package server_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/fsouza/fake-gcs-server/fakestorage"

	"github.com/goccy/bigquery-emulator/server"
	"github.com/goccy/bigquery-emulator/types"
)

func startEmptyPrefixServer(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	storageServer, err := fakestorage.NewServerWithOptions(fakestorage.Options{
		InitialObjects: []fakestorage.Object{
			{ObjectAttrs: fakestorage.ObjectAttrs{BucketName: "ext-bucket", Name: "other/readme.txt"}, Content: []byte("x")},
			{ObjectAttrs: fakestorage.ObjectAttrs{BucketName: "ext-bucket", Name: "data/rows.csv"}, Content: []byte("1\n2\n")},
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

	bqServer, err := server.New(server.TempStorage)
	if err != nil {
		t.Fatal(err)
	}
	if err := bqServer.Load(server.StructSource(types.NewProject("test", types.NewDataset("dataset1")))); err != nil {
		t.Fatal(err)
	}
	testServer := bqServer.TestServer()
	t.Cleanup(func() {
		testServer.Close()
		bqServer.Stop(ctx)
	})
	return testServer.URL + "/bigquery/v2/projects/test/datasets/dataset1/tables"
}

func emptyPrefixTable(datasetID, format, columnName string) string {
	formatField := ""
	if format != "" {
		formatField = fmt.Sprintf(`"sourceFormat": %q,`, format)
	}
	return fmt.Sprintf(`{
		"tableReference": {"projectId": "test", "datasetId": %q, "tableId": "t"},
		"schema": {"fields": [{"name": %q, "type": "INTEGER"}]},
		"externalDataConfiguration": {%s "sourceUris": ["gs://ext-bucket/none/*"]}
	}`, datasetID, columnName, formatField)
}

func TestEmptySourceExternalTableRejectsInvalidRequests(t *testing.T) {
	endpoint := startEmptyPrefixServer(t)

	cases := map[string]string{
		"a reference to another dataset": emptyPrefixTable("other", "CSV", "id"),
		"an unsupported format":          emptyPrefixTable("dataset1", "XML", "id"),
		"no format":                      emptyPrefixTable("dataset1", "", "id"),
		"a column that has a backtick":   emptyPrefixTable("dataset1", "CSV", "bad`name"),
	}
	for name, body := range cases {
		if status := requestStatus(t, http.MethodPost, endpoint, strings.TrimSpace(body), nil); status != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, status)
		}
	}
}

func TestExternalTableOverAnExistingTableIsAConflict(t *testing.T) {
	endpoint := startEmptyPrefixServer(t)
	plain := `{"tableReference": {"projectId": "test", "datasetId": "dataset1", "tableId": "t"},
		"schema": {"fields": [{"name": "id", "type": "INTEGER"}]}}`
	if status := requestStatus(t, http.MethodPost, endpoint, plain, nil); status != http.StatusOK {
		t.Fatalf("plain insert: status %d, want 200", status)
	}

	external := `{"tableReference": {"projectId": "test", "datasetId": "dataset1", "tableId": "t"},
		"schema": {"fields": [{"name": "id", "type": "INTEGER"}]},
		"externalDataConfiguration": {"sourceFormat": "CSV", "sourceUris": ["gs://ext-bucket/data/*"]}}`
	if status := requestStatus(t, http.MethodPost, endpoint, external, nil); status != http.StatusConflict {
		t.Errorf("external insert over an existing table: status %d, want 409", status)
	}
}

func TestTablesInsertRejectsAnInvalidColumnName(t *testing.T) {
	endpoint := startEmptyPrefixServer(t)
	body := `{"tableReference": {"projectId": "test", "datasetId": "dataset1", "tableId": "t"},
		"schema": {"fields": [{"name": "bad` + "`" + `name", "type": "INTEGER"}]}}`
	if status := requestStatus(t, http.MethodPost, endpoint, body, nil); status != http.StatusBadRequest {
		t.Errorf("status %d, want 400", status)
	}
}

const nestedBadColumn = `{"name": "outer", "type": "RECORD", "fields": [{"name": "bad` + "`" + `name", "type": "INTEGER"}]}`

func TestTablesInsertRejectsAnInvalidNestedColumnName(t *testing.T) {
	endpoint := startEmptyPrefixServer(t)
	plain := `{"tableReference": {"projectId": "test", "datasetId": "dataset1", "tableId": "t"},
		"schema": {"fields": [` + nestedBadColumn + `]}}`
	if status := requestStatus(t, http.MethodPost, endpoint, plain, nil); status != http.StatusBadRequest {
		t.Errorf("plain table: status %d, want 400", status)
	}
	external := `{"tableReference": {"projectId": "test", "datasetId": "dataset1", "tableId": "t"},
		"schema": {"fields": [` + nestedBadColumn + `]},
		"externalDataConfiguration": {"sourceFormat": "CSV", "sourceUris": ["gs://ext-bucket/none/*"]}}`
	if status := requestStatus(t, http.MethodPost, endpoint, external, nil); status != http.StatusBadRequest {
		t.Errorf("empty-source table: status %d, want 400", status)
	}
}

func TestEmptySourceExternalTableNeedsSchemaFields(t *testing.T) {
	endpoint := startEmptyPrefixServer(t)
	config := `"externalDataConfiguration": {"sourceFormat": "CSV", "sourceUris": ["gs://ext-bucket/none/*"]}`
	ref := `"tableReference": {"projectId": "test", "datasetId": "dataset1", "tableId": "t"}`
	for name, schema := range map[string]string{"missing": "", "an empty object": `"schema": {},`, "empty fields": `"schema": {"fields": []},`} {
		body := "{" + ref + "," + schema + config + "}"
		if status := requestStatus(t, http.MethodPost, endpoint, body, nil); status != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, status)
		}
	}
	valid := "{" + ref + `,"schema": {"fields": [{"name": "id", "type": "INTEGER"}]},` + config + "}"
	if status := requestStatus(t, http.MethodPost, endpoint, valid, nil); status != http.StatusOK {
		t.Errorf("valid retry: status %d, want 200", status)
	}
}

// An empty schema counts as no schema, so a CSV source with autodetect infers one, and a table schema with fields
// stands in for an empty external schema.
func TestExternalTableTreatsAnEmptySchemaAsMissing(t *testing.T) {
	endpoint := startEmptyPrefixServer(t)
	ref := `"tableReference": {"projectId": "test", "datasetId": "dataset1", "tableId": "t%d"}`
	config := `"externalDataConfiguration": {"sourceFormat": "CSV", "autodetect": true, "schema": {"fields": []}, "sourceUris": ["gs://ext-bucket/data/rows.csv"]}`
	withTableSchema := "{" + fmt.Sprintf(ref, 1) + `,"schema": {"fields": [{"name": "id", "type": "INTEGER"}]},` + config + "}"
	if status := requestStatus(t, http.MethodPost, endpoint, withTableSchema, nil); status != http.StatusOK {
		t.Errorf("empty external schema with a table schema: status %d, want 200", status)
	}
	autodetected := "{" + fmt.Sprintf(ref, 2) + "," + config + "}"
	if status := requestStatus(t, http.MethodPost, endpoint, autodetected, nil); status != http.StatusOK {
		t.Errorf("empty external schema with autodetect: status %d, want 200", status)
	}
	noAutodetect := "{" + fmt.Sprintf(ref, 3) + `,"externalDataConfiguration": {"sourceFormat": "CSV", "schema": {"fields": []}, "sourceUris": ["gs://ext-bucket/data/rows.csv"]}}`
	if status := requestStatus(t, http.MethodPost, endpoint, noAutodetect, nil); status != http.StatusBadRequest {
		t.Errorf("empty schema without autodetect: status %d, want 400", status)
	}
}

func TestExternalTableLoadFailureLeavesNoBackingTable(t *testing.T) {
	endpoint := startEmptyPrefixServer(t)
	ref := `"tableReference": {"projectId": "test", "datasetId": "dataset1", "tableId": "t"}`
	schema := `"schema": {"fields": [{"name": "id", "type": "INTEGER"}]}`
	failing := "{" + ref + "," + schema + `,"externalDataConfiguration": {"sourceFormat": "CSV", "sourceUris": ["gs://ext-bucket/data/rows.csv", "gs://ext-bucket/missing.csv"]}}`
	if status := requestStatus(t, http.MethodPost, endpoint, failing, nil); status != http.StatusBadRequest {
		t.Fatalf("failing load: status %d, want 400", status)
	}
	retry := "{" + ref + "," + schema + `,"externalDataConfiguration": {"sourceFormat": "CSV", "sourceUris": ["gs://ext-bucket/data/rows.csv"]}}`
	if status := requestStatus(t, http.MethodPost, endpoint, retry, nil); status != http.StatusOK {
		t.Errorf("retry after the failed load: status %d, want 200", status)
	}
}

// An external table with a source object and no schema is rejected before anything is stored, unless a CSV source
// asks for autodetect, so a retry meets the same 400 and no table remains.
func TestExternalTableWithoutASchemaIsRejectedAndLeavesNoTable(t *testing.T) {
	endpoint := startEmptyPrefixServer(t)
	ref := `"tableReference": {"projectId": "test", "datasetId": "dataset1", "tableId": "t"}`
	for _, format := range []string{"CSV", "PARQUET", "NEWLINE_DELIMITED_JSON"} {
		body := "{" + ref + `,"externalDataConfiguration": {"sourceFormat": "` + format + `", "sourceUris": ["gs://ext-bucket/data/rows.csv"]}}`
		for attempt := 1; attempt <= 2; attempt++ {
			if status := requestStatus(t, http.MethodPost, endpoint, body, nil); status != http.StatusBadRequest {
				t.Errorf("%s attempt %d: status %d, want 400", format, attempt, status)
			}
		}
		if status := requestStatus(t, http.MethodGet, endpoint+"/t", "", nil); status != http.StatusNotFound {
			t.Errorf("%s: get after the rejected insert: status %d, want 404", format, status)
		}
	}
}

func TestTablesInsertRejectsABadReferenceOrEmptySchema(t *testing.T) {
	endpoint := startEmptyPrefixServer(t)
	cases := map[string]string{
		"other_dataset": `{"tableReference": {"projectId": "test", "datasetId": "other", "tableId": "other_dataset"}, "schema": {"fields": [{"name": "id", "type": "INTEGER"}]}}`,
		"other_project": `{"tableReference": {"projectId": "elsewhere", "datasetId": "dataset1", "tableId": "other_project"}, "schema": {"fields": [{"name": "id", "type": "INTEGER"}]}}`,
		"empty_schema":  `{"tableReference": {"projectId": "test", "datasetId": "dataset1", "tableId": "empty_schema"}, "schema": {}}`,
		"empty_fields":  `{"tableReference": {"projectId": "test", "datasetId": "dataset1", "tableId": "empty_fields"}, "schema": {"fields": []}}`,
	}
	for id, body := range cases {
		if status := requestStatus(t, http.MethodPost, endpoint, body, nil); status != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", id, status)
		}
		if status := requestStatus(t, http.MethodGet, endpoint+"/"+id, "", nil); status != http.StatusNotFound {
			t.Errorf("%s: get after the rejected insert: status %d, want 404", id, status)
		}
	}
}

func TestTablesInsertRejectsAnEmptyTableID(t *testing.T) {
	endpoint := startEmptyPrefixServer(t)
	cases := map[string]string{
		"no_schema":   `{"tableReference": {"projectId": "test", "datasetId": "dataset1"}}`,
		"with_schema": `{"tableReference": {"projectId": "test", "datasetId": "dataset1", "tableId": ""}, "schema": {"fields": [{"name": "id", "type": "INTEGER"}]}}`,
	}
	for name, body := range cases {
		if status := requestStatus(t, http.MethodPost, endpoint, body, nil); status != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, status)
		}
	}
	resp, err := http.Get(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	listed, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(listed), "tableReference") {
		t.Errorf("the rejected inserts left a table behind: %s", listed)
	}
}
