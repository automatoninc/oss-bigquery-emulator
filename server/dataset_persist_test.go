package server_test

import (
	"bytes"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/goccy/go-json"

	bigqueryv2 "google.golang.org/api/bigquery/v2"
)

// datasets.patch and datasets.update store the change, so a later datasets.get returns it.
func TestDatasetPatchAndUpdateArePersisted(t *testing.T) {
	base := startDatasetServer(t)
	inserted := insertDataset(t, base, "persisted", nil)

	patched := sendDataset(t, http.MethodPatch, base+"/datasets/persisted", &bigqueryv2.Dataset{Description: "patched"})
	fetched := sendDataset(t, http.MethodGet, base+"/datasets/persisted", nil)
	if fetched.Description != "patched" || fetched.Etag != patched.Etag || fetched.LastModifiedTime != patched.LastModifiedTime {
		t.Errorf("get after patch: description %q etag %q modified %d, patch answered etag %q modified %d",
			fetched.Description, fetched.Etag, fetched.LastModifiedTime, patched.Etag, patched.LastModifiedTime)
	}

	updated := sendDataset(t, http.MethodPut, base+"/datasets/persisted", &bigqueryv2.Dataset{Description: "updated"})
	fetched = sendDataset(t, http.MethodGet, base+"/datasets/persisted", nil)
	if fetched.Description != "updated" || fetched.Etag != updated.Etag || fetched.CreationTime != inserted.CreationTime {
		t.Errorf("get after update: description %q etag %q creation %d, update answered etag %q, insert creation %d",
			fetched.Description, fetched.Etag, fetched.CreationTime, updated.Etag, inserted.CreationTime)
	}
}

func TestDatasetPatchStoresAnAccessListAndLeavesItAlone(t *testing.T) {
	base := startDatasetServer(t)
	insertDataset(t, base, "access", nil)
	reader := &bigqueryv2.DatasetAccess{Role: "READER", UserByEmail: "analyst@example.com"}

	sendDataset(t, http.MethodPatch, base+"/datasets/access", &bigqueryv2.Dataset{Access: []*bigqueryv2.DatasetAccess{reader}})
	fetched := sendDataset(t, http.MethodGet, base+"/datasets/access", nil)
	if !reflect.DeepEqual(fetched.Access, []*bigqueryv2.DatasetAccess{reader}) {
		t.Fatalf("access after the patch = %+v", fetched.Access)
	}

	sendDataset(t, http.MethodPatch, base+"/datasets/access", &bigqueryv2.Dataset{Description: "no access in this patch"})
	fetched = sendDataset(t, http.MethodGet, base+"/datasets/access", nil)
	if !reflect.DeepEqual(fetched.Access, []*bigqueryv2.DatasetAccess{reader}) {
		t.Errorf("a patch without access changed the list: %+v", fetched.Access)
	}
}

func TestDatasetUpdateKeepsTheLocationAndReference(t *testing.T) {
	base := startDatasetServer(t)
	insertDataset(t, base, "immutable", &bigqueryv2.Dataset{Location: "EU"})

	updated := sendDataset(t, http.MethodPut, base+"/datasets/immutable", &bigqueryv2.Dataset{Labels: map[string]string{"k": "v"}})
	fetched := sendDataset(t, http.MethodGet, base+"/datasets/immutable", nil)

	for name, dataset := range map[string]*bigqueryv2.Dataset{"update": updated, "get": fetched} {
		if dataset.Location != "EU" || dataset.DatasetReference == nil || dataset.DatasetReference.DatasetId != "immutable" {
			t.Errorf("%s: location %q, reference %+v", name, dataset.Location, dataset.DatasetReference)
		}
	}
}

func TestDatasetPatchKeepsTheCaseSensitivityFlag(t *testing.T) {
	base := startDatasetServer(t)
	insertDataset(t, base, "flag", &bigqueryv2.Dataset{IsCaseInsensitive: true})

	sendDataset(t, http.MethodPatch, base+"/datasets/flag", &bigqueryv2.Dataset{Description: "only a description"})

	if fetched := sendDataset(t, http.MethodGet, base+"/datasets/flag", nil); !fetched.IsCaseInsensitive {
		t.Error("a patch without the flag reset isCaseInsensitive")
	}
}

func TestDatasetSelfLinkFollowsTheFirstForwardedValue(t *testing.T) {
	base := startDatasetServer(t)
	body, err := json.Marshal(&bigqueryv2.Dataset{DatasetReference: &bigqueryv2.DatasetReference{ProjectId: "test", DatasetId: "forwarded"}})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, base+"/datasets", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-Proto", "https, http")
	req.Header.Set("X-Forwarded-Host", "bq.example.test, internal.example.test")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var inserted bigqueryv2.Dataset
	if err := json.NewDecoder(res.Body).Decode(&inserted); err != nil {
		t.Fatal(err)
	}

	want := "https://bq.example.test/bigquery/v2/projects/test/datasets/forwarded"
	if inserted.SelfLink != want {
		t.Errorf("selfLink = %q, want %q", inserted.SelfLink, want)
	}
}

func TestDatasetPatchCanClearAFlag(t *testing.T) {
	base := startDatasetServer(t)
	insertDataset(t, base, "clearable", &bigqueryv2.Dataset{IsCaseInsensitive: true})

	patchRaw(t, base+"/datasets/clearable", `{"isCaseInsensitive": false}`)

	if fetched := sendDataset(t, http.MethodGet, base+"/datasets/clearable", nil); fetched.IsCaseInsensitive {
		t.Error("a patch that sent isCaseInsensitive=false left the flag on")
	}
}

// The real service merges the labels of a patch key by key, and a key that is null is deleted.
func TestDatasetPatchMergesLabelsAndDeletesANullKey(t *testing.T) {
	base := startDatasetServer(t)
	insertDataset(t, base, "labelled", &bigqueryv2.Dataset{Labels: map[string]string{"a": "1", "b": "2"}})

	patchRaw(t, base+"/datasets/labelled", `{"labels": {"c": "3", "a": null}}`)

	fetched := sendDataset(t, http.MethodGet, base+"/datasets/labelled", nil)
	if want := map[string]string{"b": "2", "c": "3"}; !reflect.DeepEqual(fetched.Labels, want) {
		t.Errorf("labels = %v, want %v", fetched.Labels, want)
	}
}

func TestDatasetPatchRejectsABodyThatIsNotAnObject(t *testing.T) {
	base := startDatasetServer(t)
	insertDataset(t, base, "strict", nil)

	for _, body := range []string{`[]`, `null`, `"text"`} {
		req, err := http.NewRequest(http.MethodPatch, base+"/datasets/strict", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("PATCH %s: status %d, want 400", body, res.StatusCode)
		}
	}
	if fetched := sendDataset(t, http.MethodGet, base+"/datasets/strict", nil); fetched.LastModifiedTime != fetched.CreationTime {
		t.Errorf("a rejected patch moved the modified time: %d vs %d", fetched.LastModifiedTime, fetched.CreationTime)
	}
}

func TestDatasetSelfLinkAcceptsABracketedIPv6ForwardedHost(t *testing.T) {
	base := startDatasetServer(t)
	body, err := json.Marshal(&bigqueryv2.Dataset{DatasetReference: &bigqueryv2.DatasetReference{ProjectId: "test", DatasetId: "ipv6"}})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, base+"/datasets", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-Host", "[::1]:9050")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var inserted bigqueryv2.Dataset
	if err := json.NewDecoder(res.Body).Decode(&inserted); err != nil {
		t.Fatal(err)
	}

	if want := "http://[::1]:9050/bigquery/v2/projects/test/datasets/ipv6"; inserted.SelfLink != want {
		t.Errorf("selfLink = %q, want %q", inserted.SelfLink, want)
	}
}

// A patch stores every writable field it sends.
func TestDatasetPatchStoresTheDefaultsAndTheBillingModel(t *testing.T) {
	base := startDatasetServer(t)
	insertDataset(t, base, "defaults", nil)

	patchRaw(t, base+"/datasets/defaults", `{
		"defaultTableExpirationMs": "3600000",
		"defaultPartitionExpirationMs": "7200000",
		"defaultCollation": "und:ci",
		"defaultRoundingMode": "ROUND_HALF_EVEN_ROUNDING_MODE",
		"storageBillingModel": "PHYSICAL",
		"defaultEncryptionConfiguration": {"kmsKeyName": "projects/p/locations/l/keyRings/r/cryptoKeys/k"}
	}`)

	fetched := sendDataset(t, http.MethodGet, base+"/datasets/defaults", nil)
	if fetched.DefaultTableExpirationMs != 3600000 || fetched.DefaultPartitionExpirationMs != 7200000 ||
		fetched.DefaultCollation != "und:ci" || fetched.DefaultRoundingMode != "ROUND_HALF_EVEN_ROUNDING_MODE" ||
		fetched.StorageBillingModel != "PHYSICAL" || fetched.DefaultEncryptionConfiguration == nil ||
		fetched.DefaultEncryptionConfiguration.KmsKeyName != "projects/p/locations/l/keyRings/r/cryptoKeys/k" {
		t.Errorf("after the patch: %+v", fetched)
	}
}

// Concurrent patches that change different fields all survive.
func TestConcurrentPatchesKeepEveryLabel(t *testing.T) {
	base := startDatasetServer(t)
	insertDataset(t, base, "busy", nil)

	const patches = 12
	var wg sync.WaitGroup
	for i := 0; i < patches; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			patchRaw(t, base+"/datasets/busy", fmt.Sprintf(`{"labels": {"k%d": "v"}}`, i))
		}(i)
	}
	wg.Wait()

	if fetched := sendDataset(t, http.MethodGet, base+"/datasets/busy", nil); len(fetched.Labels) != patches {
		t.Errorf("%d of %d concurrent patches survived: %v", len(fetched.Labels), patches, fetched.Labels)
	}
}

// The server runs one request at a time, so concurrent patches of two datasets and a delete of one of them lose no
// change and answer no error.
func TestConcurrentPatchesAndADeleteLoseNoChange(t *testing.T) {
	base := startDatasetServer(t)
	insertDataset(t, base, "kept", nil)
	insertDataset(t, base, "doomed", nil)

	const patches = 8
	var wg sync.WaitGroup
	statuses := make(chan string, 2*patches+2)
	send := func(method, url, body string) {
		defer wg.Done()
		req, err := http.NewRequest(method, url, strings.NewReader(body))
		if err != nil {
			statuses <- err.Error()
			return
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			statuses <- err.Error()
			return
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusNotFound {
			statuses <- fmt.Sprintf("%s %s: status %d", method, url, res.StatusCode)
		}
	}
	for i := 0; i < patches; i++ {
		wg.Add(2)
		go send(http.MethodPatch, base+"/datasets/kept", fmt.Sprintf(`{"labels": {"k%d": "v"}}`, i))
		go send(http.MethodPatch, base+"/datasets/doomed", fmt.Sprintf(`{"labels": {"k%d": "v"}}`, i))
	}
	wg.Add(2)
	go send(http.MethodPatch, base+"/datasets/kept", `{"description": "same"}`)
	go send(http.MethodDelete, base+"/datasets/doomed", "")
	wg.Wait()
	close(statuses)
	for status := range statuses {
		t.Error(status)
	}

	fetched := sendDataset(t, http.MethodGet, base+"/datasets/kept", nil)
	if len(fetched.Labels) != patches || fetched.Description != "same" {
		t.Errorf("%d of %d label patches survived, description %q", len(fetched.Labels), patches, fetched.Description)
	}
	res, err := http.Get(base + "/datasets/doomed")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("GET of the deleted dataset: status %d", res.StatusCode)
	}
}

func TestDatasetPatchKeepsFieldsItDoesNotSend(t *testing.T) {
	base := startDatasetServer(t)
	insertDataset(t, base, "kept", &bigqueryv2.Dataset{IsCaseInsensitive: true, Labels: map[string]string{"k": "v"}, Description: "d"})

	patchRaw(t, base+"/datasets/kept", `{"friendlyName": "Friendly"}`)

	fetched := sendDataset(t, http.MethodGet, base+"/datasets/kept", nil)
	if !fetched.IsCaseInsensitive || fetched.Labels["k"] != "v" || fetched.Description != "d" || fetched.FriendlyName != "Friendly" {
		t.Errorf("after a patch of friendlyName: %+v", fetched)
	}
}

func TestDatasetPatchCannotMoveTheDataset(t *testing.T) {
	base := startDatasetServer(t)
	insertDataset(t, base, "pinned", &bigqueryv2.Dataset{Location: "US"})

	patchRaw(t, base+"/datasets/pinned", `{"location": "EU", "description": "moved?"}`)

	fetched := sendDataset(t, http.MethodGet, base+"/datasets/pinned", nil)
	if fetched.Location != "US" || fetched.Description != "moved?" {
		t.Errorf("location %q, description %q", fetched.Location, fetched.Description)
	}
}

func TestDatasetSelfLinkIgnoresAForwardedHostThatIsNotAHost(t *testing.T) {
	base := startDatasetServer(t)
	body, err := json.Marshal(&bigqueryv2.Dataset{DatasetReference: &bigqueryv2.DatasetReference{ProjectId: "test", DatasetId: "badhost"}})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, base+"/datasets", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-Host", "evil.example/path?x=1")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var inserted bigqueryv2.Dataset
	if err := json.NewDecoder(res.Body).Decode(&inserted); err != nil {
		t.Fatal(err)
	}

	if strings.Contains(inserted.SelfLink, "evil.example") {
		t.Errorf("selfLink follows a forwarded host that is not a host: %q", inserted.SelfLink)
	}
}

func patchRaw(t *testing.T, url, body string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPatch, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("PATCH %s: status %d", url, res.StatusCode)
	}
}

func TestDatasetUpdateRejectsABodyThatIsNotAnObject(t *testing.T) {
	base := startDatasetServer(t)
	insertDataset(t, base, "strictput", &bigqueryv2.Dataset{Description: "kept", Labels: map[string]string{"a": "1"}})

	for _, body := range []string{`[]`, `null`, `"text"`} {
		req, err := http.NewRequest(http.MethodPut, base+"/datasets/strictput", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("PUT %s: status %d, want 400", body, res.StatusCode)
		}
	}
	if fetched := sendDataset(t, http.MethodGet, base+"/datasets/strictput", nil); fetched.Description != "kept" || fetched.Labels["a"] != "1" {
		t.Errorf("a rejected update changed the dataset: %q %v", fetched.Description, fetched.Labels)
	}
}

func TestDatasetPatchClearsEveryLabelWithNull(t *testing.T) {
	base := startDatasetServer(t)
	insertDataset(t, base, "clearlabels", &bigqueryv2.Dataset{Labels: map[string]string{"a": "1", "b": "2"}})

	patchRaw(t, base+"/datasets/clearlabels", `{"labels": null}`)

	if fetched := sendDataset(t, http.MethodGet, base+"/datasets/clearlabels", nil); len(fetched.Labels) != 0 {
		t.Errorf("labels after a null patch = %v", fetched.Labels)
	}
}

func TestDatasetPatchRejectsLabelsThatAreNotAnObject(t *testing.T) {
	base := startDatasetServer(t)
	insertDataset(t, base, "badlabels", &bigqueryv2.Dataset{Labels: map[string]string{"a": "1"}})

	for _, body := range []string{`{"labels": "text"}`, `{"labels": []}`} {
		req, err := http.NewRequest(http.MethodPatch, base+"/datasets/badlabels", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("PATCH %s: status %d, want 400", body, res.StatusCode)
		}
	}
	if fetched := sendDataset(t, http.MethodGet, base+"/datasets/badlabels", nil); fetched.Labels["a"] != "1" {
		t.Errorf("a rejected patch changed the labels: %v", fetched.Labels)
	}
}

func TestDatasetPatchStoresResourceTagsAndTheExternalSettings(t *testing.T) {
	base := startDatasetServer(t)
	insertDataset(t, base, "tagged", nil)

	patchRaw(t, base+"/datasets/tagged", `{
		"resourceTags": {"env": "test"},
		"externalDatasetReference": {"connection": "c", "externalSource": "s"},
		"externalCatalogDatasetOptions": {"defaultStorageLocationUri": "gs://bucket/path"}
	}`)
	fetched := sendDataset(t, http.MethodGet, base+"/datasets/tagged", nil)

	if fetched.ResourceTags["env"] != "test" {
		t.Errorf("resourceTags = %v", fetched.ResourceTags)
	}
	if fetched.ExternalDatasetReference == nil || fetched.ExternalDatasetReference.Connection != "c" {
		t.Errorf("externalDatasetReference = %+v", fetched.ExternalDatasetReference)
	}
	if fetched.ExternalCatalogDatasetOptions == nil || fetched.ExternalCatalogDatasetOptions.DefaultStorageLocationUri != "gs://bucket/path" {
		t.Errorf("externalCatalogDatasetOptions = %+v", fetched.ExternalCatalogDatasetOptions)
	}
}

func requestStatus(t *testing.T, method, url, body string, headers map[string]string) int {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

func TestDatasetWritesHonorIfMatch(t *testing.T) {
	base := startDatasetServer(t)
	inserted := insertDataset(t, base, "guarded", nil)
	sendDataset(t, http.MethodPatch, base+"/datasets/guarded", &bigqueryv2.Dataset{Description: "newer"})

	for _, method := range []string{http.MethodPatch, http.MethodPut} {
		status := requestStatus(t, method, base+"/datasets/guarded", `{"description": "stale"}`, map[string]string{"If-Match": inserted.Etag})
		if status != http.StatusPreconditionFailed {
			t.Errorf("%s with a stale etag: status %d, want 412", method, status)
		}
	}
	current := sendDataset(t, http.MethodGet, base+"/datasets/guarded", nil)
	if current.Description != "newer" {
		t.Errorf("a stale write changed the dataset: %q", current.Description)
	}
	if status := requestStatus(t, http.MethodPatch, base+"/datasets/guarded", `{"description": "fresh"}`, map[string]string{"If-Match": current.Etag}); status != http.StatusOK {
		t.Errorf("PATCH with the current etag: status %d, want 200", status)
	}
}

func TestDatasetUpdateKeepsTheLinkedDatasetSource(t *testing.T) {
	base := startDatasetServer(t)
	source := &bigqueryv2.LinkedDatasetSource{SourceDataset: &bigqueryv2.DatasetReference{ProjectId: "test", DatasetId: "origin"}}
	insertDataset(t, base, "linked", &bigqueryv2.Dataset{LinkedDatasetSource: source})

	sendDataset(t, http.MethodPut, base+"/datasets/linked", &bigqueryv2.Dataset{Description: "only a description"})
	fetched := sendDataset(t, http.MethodGet, base+"/datasets/linked", nil)

	if fetched.LinkedDatasetSource == nil || fetched.LinkedDatasetSource.SourceDataset == nil || fetched.LinkedDatasetSource.SourceDataset.DatasetId != "origin" {
		t.Errorf("linkedDatasetSource after the update = %+v", fetched.LinkedDatasetSource)
	}
}

func TestDatasetWithoutALocationCannotBeMovedByAnUpdate(t *testing.T) {
	base := startDatasetServer(t)
	insertDataset(t, base, "nolocation", nil)

	sendDataset(t, http.MethodPut, base+"/datasets/nolocation", &bigqueryv2.Dataset{Location: "EU"})
	fetched := sendDataset(t, http.MethodGet, base+"/datasets/nolocation", nil)

	if fetched.Location != "US" {
		t.Errorf("location after an update that names EU = %q, want US", fetched.Location)
	}
}

func TestDatasetUpdateModeLimitsWhatAWriteChanges(t *testing.T) {
	base := startDatasetServer(t)
	owner := &bigqueryv2.DatasetAccess{Role: "OWNER", UserByEmail: "owner@example.com"}
	insertDataset(t, base, "modes", &bigqueryv2.Dataset{Description: "kept", Access: []*bigqueryv2.DatasetAccess{owner}})

	sendDataset(t, http.MethodPut, base+"/datasets/modes?updateMode=UPDATE_METADATA", &bigqueryv2.Dataset{Description: "metadata only"})
	fetched := sendDataset(t, http.MethodGet, base+"/datasets/modes", nil)
	if fetched.Description != "metadata only" || !reflect.DeepEqual(fetched.Access, []*bigqueryv2.DatasetAccess{owner}) {
		t.Errorf("UPDATE_METADATA: description %q, access %+v", fetched.Description, fetched.Access)
	}

	reader := &bigqueryv2.DatasetAccess{Role: "READER", UserByEmail: "reader@example.com"}
	sendDataset(t, http.MethodPatch, base+"/datasets/modes?updateMode=UPDATE_ACL",
		&bigqueryv2.Dataset{Description: "ignored", Access: []*bigqueryv2.DatasetAccess{reader}})
	fetched = sendDataset(t, http.MethodGet, base+"/datasets/modes", nil)
	if fetched.Description != "metadata only" || !reflect.DeepEqual(fetched.Access, []*bigqueryv2.DatasetAccess{reader}) {
		t.Errorf("UPDATE_ACL: description %q, access %+v", fetched.Description, fetched.Access)
	}
}

func TestDatasetIfMatchAcceptsAListOfEtags(t *testing.T) {
	base := startDatasetServer(t)
	stale := insertDataset(t, base, "etaglist", nil)
	sendDataset(t, http.MethodPatch, base+"/datasets/etaglist", &bigqueryv2.Dataset{Description: "newer"})
	current := sendDataset(t, http.MethodGet, base+"/datasets/etaglist", nil)

	header := fmt.Sprintf("%q, %q", stale.Etag, current.Etag)
	if status := requestStatus(t, http.MethodPatch, base+"/datasets/etaglist", `{"description": "list"}`, map[string]string{"If-Match": header}); status != http.StatusOK {
		t.Errorf("If-Match that lists the current etag: status %d, want 200", status)
	}
	if status := requestStatus(t, http.MethodPatch, base+"/datasets/etaglist", `{"description": "list"}`, map[string]string{"If-Match": stale.Etag + ", \"other\""}); status != http.StatusPreconditionFailed {
		t.Errorf("If-Match that lists only stale etags: status %d, want 412", status)
	}
}

func getJSON(t *testing.T, url string) map[string]any {
	t.Helper()
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDatasetPatchMergesResourceTagsAndNestedExternalObjects(t *testing.T) {
	base := startDatasetServer(t)
	insertDataset(t, base, "merged", nil)
	patchRaw(t, base+"/datasets/merged", `{
		"resourceTags": {"a": "1", "b": "2"},
		"externalDatasetReference": {"connection": "c", "externalSource": "s"},
		"externalCatalogDatasetOptions": {"defaultStorageLocationUri": "gs://b/p", "parameters": {"x": "1", "y": "2"}}
	}`)
	patchRaw(t, base+"/datasets/merged", `{
		"resourceTags": {"c": "3", "b": null},
		"externalDatasetReference": {"externalSource": null},
		"externalCatalogDatasetOptions": {"parameters": {"z": "3", "x": null}}
	}`)
	fetched := sendDataset(t, http.MethodGet, base+"/datasets/merged", nil)

	if want := map[string]string{"a": "1", "c": "3"}; !reflect.DeepEqual(fetched.ResourceTags, want) {
		t.Errorf("resourceTags = %v, want %v", fetched.ResourceTags, want)
	}
	if ref := fetched.ExternalDatasetReference; ref == nil || ref.Connection != "c" || ref.ExternalSource != "" {
		t.Errorf("externalDatasetReference = %+v", ref)
	}
	opts := fetched.ExternalCatalogDatasetOptions
	if opts == nil || opts.DefaultStorageLocationUri != "gs://b/p" || !reflect.DeepEqual(opts.Parameters, map[string]string{"y": "2", "z": "3"}) {
		t.Errorf("externalCatalogDatasetOptions = %+v", opts)
	}

	patchRaw(t, base+"/datasets/merged", `{"externalDatasetReference": null, "resourceTags": null}`)
	fetched = sendDataset(t, http.MethodGet, base+"/datasets/merged", nil)
	if fetched.ExternalDatasetReference != nil || len(fetched.ResourceTags) != 0 {
		t.Errorf("null did not clear: %+v %v", fetched.ExternalDatasetReference, fetched.ResourceTags)
	}
}

// A null member of a nested patch object is left out even when the stored dataset has no object there (RFC 7396).
func TestDatasetPatchOmitsANullMemberOfANewNestedObject(t *testing.T) {
	base := startDatasetServer(t)
	insertDataset(t, base, "freshnested", nil)
	patchRaw(t, base+"/datasets/freshnested", `{"externalCatalogDatasetOptions": {"parameters": {"k": null, "j": "1"}}}`)
	fetched := sendDataset(t, http.MethodGet, base+"/datasets/freshnested", nil)
	opts := fetched.ExternalCatalogDatasetOptions
	if opts == nil || !reflect.DeepEqual(opts.Parameters, map[string]string{"j": "1"}) {
		t.Errorf("externalCatalogDatasetOptions = %+v", opts)
	}
}

func TestDatasetPatchIgnoresTheOutputOnlyTagsField(t *testing.T) {
	base := startDatasetServer(t)
	insertDataset(t, base, "outputtags", nil)
	patchRaw(t, base+"/datasets/outputtags", `{"tags": [{"tagKey": "k", "tagValue": "v"}]}`)
	if fetched := sendDataset(t, http.MethodGet, base+"/datasets/outputtags", nil); len(fetched.Tags) != 0 {
		t.Errorf("tags = %+v, want none", fetched.Tags)
	}
}

func TestDatasetUpdateIgnoresTheOutputOnlyTagsField(t *testing.T) {
	base := startDatasetServer(t)
	insertDataset(t, base, "outputtagsput", nil)
	sendDataset(t, http.MethodPut, base+"/datasets/outputtagsput", &bigqueryv2.Dataset{Tags: []*bigqueryv2.DatasetTags{{TagKey: "k", TagValue: "v"}}})
	if fetched := sendDataset(t, http.MethodGet, base+"/datasets/outputtagsput", nil); len(fetched.Tags) != 0 {
		t.Errorf("tags = %+v, want none", fetched.Tags)
	}
}

func TestDatasetListIncludesTheExternalDatasetReference(t *testing.T) {
	base := startDatasetServer(t)
	insertDataset(t, base, "listed", &bigqueryv2.Dataset{ExternalDatasetReference: &bigqueryv2.ExternalDatasetReference{Connection: "c", ExternalSource: "s"}})
	entries, _ := getJSON(t, base+"/datasets")["datasets"].([]any)
	if len(entries) != 1 {
		t.Fatalf("entries = %v", entries)
	}
	ref, _ := entries[0].(map[string]any)["externalDatasetReference"].(map[string]any)
	if ref["connection"] != "c" || ref["externalSource"] != "s" {
		t.Errorf("externalDatasetReference = %v", ref)
	}
}

func TestDatasetWritesRejectAnUnknownUpdateMode(t *testing.T) {
	base := startDatasetServer(t)
	insertDataset(t, base, "badmode", &bigqueryv2.Dataset{Description: "kept"})
	for _, method := range []string{http.MethodPatch, http.MethodPut} {
		if status := requestStatus(t, method, base+"/datasets/badmode?updateMode=UPDATE_BOGUS", `{"description": "changed"}`, nil); status != http.StatusBadRequest {
			t.Errorf("%s with an unknown updateMode: status %d, want 400", method, status)
		}
	}
	if fetched := sendDataset(t, http.MethodGet, base+"/datasets/badmode", nil); fetched.Description != "kept" {
		t.Errorf("a rejected write changed the dataset: %q", fetched.Description)
	}
	for _, mode := range []string{"UPDATE_MODE_UNSPECIFIED", "UPDATE_METADATA", "UPDATE_ACL", "UPDATE_FULL"} {
		if status := requestStatus(t, http.MethodPatch, base+"/datasets/badmode?updateMode="+mode, `{"description": "ok"}`, nil); status != http.StatusOK {
			t.Errorf("updateMode %s: status %d, want 200", mode, status)
		}
	}
}

func TestDatasetIfMatchJoinsRepeatedHeaders(t *testing.T) {
	base := startDatasetServer(t)
	stale := insertDataset(t, base, "twoheaders", nil)
	sendDataset(t, http.MethodPatch, base+"/datasets/twoheaders", &bigqueryv2.Dataset{Description: "newer"})
	current := sendDataset(t, http.MethodGet, base+"/datasets/twoheaders", nil)

	req, err := http.NewRequest(http.MethodPatch, base+"/datasets/twoheaders", strings.NewReader(`{"description": "x"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Add("If-Match", stale.Etag)
	req.Header.Add("If-Match", current.Etag)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Errorf("two If-Match headers, the second current: status %d, want 200", res.StatusCode)
	}
}
