package server_test

import (
	"bytes"
	"context"
	"net/http"
	"testing"

	"github.com/goccy/bigquery-emulator/server"
	"github.com/goccy/bigquery-emulator/types"
	"github.com/goccy/go-json"
	bigqueryv2 "google.golang.org/api/bigquery/v2"
)

// A dataset resource carries its output fields after a create, a get, or an update.

func startDatasetServer(t *testing.T, seeded ...string) string {
	t.Helper()
	ctx := context.Background()
	bqServer, err := server.New(server.TempStorage)
	if err != nil {
		t.Fatal(err)
	}
	datasets := []*types.Dataset{}
	for _, id := range seeded {
		datasets = append(datasets, types.NewDataset(id))
	}
	if err := bqServer.Load(server.StructSource(types.NewProject("test", datasets...))); err != nil {
		t.Fatal(err)
	}
	testServer := bqServer.TestServer()
	t.Cleanup(func() {
		testServer.Close()
		bqServer.Stop(ctx)
	})
	return testServer.URL + "/bigquery/v2/projects/test"
}

func sendDataset(t *testing.T, method, url string, dataset *bigqueryv2.Dataset) *bigqueryv2.Dataset {
	t.Helper()
	var body []byte
	if dataset != nil {
		var err error
		if body, err = json.Marshal(dataset); err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("%s %s: status = %d", method, url, res.StatusCode)
	}
	var out bigqueryv2.Dataset
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return &out
}

func insertDataset(t *testing.T, base, id string, extra *bigqueryv2.Dataset) *bigqueryv2.Dataset {
	t.Helper()
	dataset := &bigqueryv2.Dataset{}
	if extra != nil {
		*dataset = *extra
	}
	dataset.DatasetReference = &bigqueryv2.DatasetReference{ProjectId: "test", DatasetId: id}
	return sendDataset(t, http.MethodPost, base+"/datasets", dataset)
}

func assertResourceFields(t *testing.T, dataset *bigqueryv2.Dataset, id string) {
	t.Helper()
	if dataset.Kind != "bigquery#dataset" {
		t.Errorf("kind = %q", dataset.Kind)
	}
	if dataset.Id != "test:"+id {
		t.Errorf("id = %q", dataset.Id)
	}
	if dataset.Etag == "" {
		t.Error("etag is empty")
	}
	if dataset.SelfLink == "" {
		t.Error("selfLink is empty")
	}
	if dataset.CreationTime == 0 || dataset.LastModifiedTime == 0 {
		t.Errorf("creationTime = %d, lastModifiedTime = %d", dataset.CreationTime, dataset.LastModifiedTime)
	}
	if dataset.Location == "" {
		t.Error("location is empty")
	}
	if dataset.DatasetReference == nil || dataset.DatasetReference.DatasetId != id {
		t.Errorf("datasetReference = %+v", dataset.DatasetReference)
	}
}

func TestDatasetResourceFields(t *testing.T) {
	base := startDatasetServer(t)

	inserted := insertDataset(t, base, "resource_fields", nil)
	fetched := sendDataset(t, http.MethodGet, base+"/datasets/resource_fields", nil)

	for name, dataset := range map[string]*bigqueryv2.Dataset{"insert": inserted, "get": fetched} {
		t.Run(name, func(t *testing.T) {
			assertResourceFields(t, dataset, "resource_fields")
			if dataset.Location != "US" {
				t.Errorf("location = %q", dataset.Location)
			}
		})
	}
	if inserted.CreationTime != fetched.CreationTime || inserted.Etag != fetched.Etag {
		t.Errorf("insert and get disagree: %d %q vs %d %q", inserted.CreationTime, inserted.Etag, fetched.CreationTime, fetched.Etag)
	}
}

func TestDatasetInsertIgnoresOutputOnlyFields(t *testing.T) {
	base := startDatasetServer(t)

	inserted := insertDataset(t, base, "output_only", &bigqueryv2.Dataset{
		Etag: "caller-etag", CreationTime: 1, LastModifiedTime: 1, SelfLink: "caller-link", Location: "EU",
	})

	if inserted.Etag == "caller-etag" || inserted.CreationTime == 1 || inserted.LastModifiedTime == 1 || inserted.SelfLink == "caller-link" {
		t.Errorf("the caller's output-only fields were kept: %+v", inserted)
	}
	if inserted.Location != "EU" {
		t.Errorf("location = %q, want the caller's EU", inserted.Location)
	}
}

func TestDatasetPatchAndUpdateKeepTheResourceFields(t *testing.T) {
	base := startDatasetServer(t)
	inserted := insertDataset(t, base, "changes", nil)

	patched := sendDataset(t, http.MethodPatch, base+"/datasets/changes", &bigqueryv2.Dataset{Description: "patched"})
	assertResourceFields(t, patched, "changes")
	if patched.CreationTime != inserted.CreationTime {
		t.Errorf("patch changed creationTime: %d -> %d", inserted.CreationTime, patched.CreationTime)
	}
	if patched.LastModifiedTime <= inserted.LastModifiedTime || patched.Etag == inserted.Etag {
		t.Errorf("patch left lastModifiedTime %d -> %d and etag %q -> %q", inserted.LastModifiedTime, patched.LastModifiedTime, inserted.Etag, patched.Etag)
	}

	updated := sendDataset(t, http.MethodPut, base+"/datasets/changes", &bigqueryv2.Dataset{Description: "updated"})
	assertResourceFields(t, updated, "changes")
	if updated.CreationTime != inserted.CreationTime {
		t.Errorf("update changed creationTime: %d -> %d", inserted.CreationTime, updated.CreationTime)
	}
	if updated.LastModifiedTime <= patched.LastModifiedTime || updated.Etag == patched.Etag {
		t.Errorf("update left lastModifiedTime %d -> %d and etag %q -> %q", patched.LastModifiedTime, updated.LastModifiedTime, patched.Etag, updated.Etag)
	}

}

func TestDatasetLoadedWithoutTimesHasTheResourceFields(t *testing.T) {
	base := startDatasetServer(t, "seeded")

	first := sendDataset(t, http.MethodGet, base+"/datasets/seeded", nil)
	second := sendDataset(t, http.MethodGet, base+"/datasets/seeded", nil)

	assertResourceFields(t, first, "seeded")
	if first.CreationTime != second.CreationTime || first.Etag != second.Etag {
		t.Errorf("two reads of one dataset disagree: %d %q vs %d %q", first.CreationTime, first.Etag, second.CreationTime, second.Etag)
	}
}

func TestDatasetListEntriesUseTheResourceIdentity(t *testing.T) {
	base := startDatasetServer(t)
	insertDataset(t, base, "listed", nil)

	res, err := http.Get(base + "/datasets")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var list bigqueryv2.DatasetList
	if err := json.NewDecoder(res.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	for _, entry := range list.Datasets {
		if entry.DatasetReference.DatasetId != "listed" {
			continue
		}
		if entry.Id != "test:listed" || entry.Kind != "bigquery#dataset" || entry.Location != "US" {
			t.Errorf("list entry = id %q, kind %q, location %q", entry.Id, entry.Kind, entry.Location)
		}
		return
	}
	t.Fatal("the dataset is not listed")
}

// A dataset insert that names no dataset is a client error, which a client does not retry.
func TestDatasetsInsertWithoutADatasetIDIsBadRequest(t *testing.T) {
	base := startDatasetServer(t)
	for name, body := range map[string]string{
		"no reference": `{}`,
		"empty id":     `{"datasetReference": {"projectId": "test", "datasetId": ""}}`,
	} {
		if status := requestStatus(t, http.MethodPost, base+"/datasets", body, nil); status != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, status)
		}
	}
}

func TestDatasetsInsertRejectsIdsOutsideTheAllowedCharacters(t *testing.T) {
	endpoint := startDatasetServer(t) + "/datasets"
	for _, id := range []string{"a`b", "a-b", "a b", "a.b", "a\\\\b"} {
		body := `{"datasetReference": {"projectId": "test", "datasetId": "` + id + `"}}`
		if status := requestStatus(t, http.MethodPost, endpoint, body, nil); status != http.StatusBadRequest {
			t.Errorf("dataset id %q: status %d, want 400", id, status)
		}
	}
	ok := `{"datasetReference": {"projectId": "test", "datasetId": "Good_1"}}`
	if status := requestStatus(t, http.MethodPost, endpoint, ok, nil); status != http.StatusOK {
		t.Errorf("valid dataset id: status %d, want 200", status)
	}
}
