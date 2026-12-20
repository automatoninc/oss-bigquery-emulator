package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/goccy/go-json"
	bigqueryv2 "google.golang.org/api/bigquery/v2"
)

const (
	defaultDatasetLocation = "US"
	datasetKind            = "bigquery#dataset"
)

// forwardedHost is a host name or an address with an optional port. A forwarded header that holds anything else, such
// as a path, is not used to build a link.
var forwardedHost = regexp.MustCompile(`^(\[[0-9A-Fa-f:.]+\]|[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?)(:[0-9]{1,5})?$`)

// legacyDatasetTime stands in for the creation time of a dataset that was stored without one, such as one loaded
// from a source file. It is fixed, so such a dataset reports the same times, and the same etag, after every restart.
const legacyDatasetTime int64 = 1704067200000 // 2024-01-01T00:00:00Z

// requestBaseURL is the address that a selfLink points back to: the host the client reached the emulator at,
// or the host a proxy in front of the emulator forwarded.
func requestBaseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if forwarded := firstForwardedValue(r.Header.Get("X-Forwarded-Proto")); forwarded == "http" || forwarded == "https" {
		scheme = forwarded
	}
	host := r.Host
	if forwarded := firstForwardedValue(r.Header.Get("X-Forwarded-Host")); forwardedHost.MatchString(forwarded) {
		host = forwarded
	}
	return fmt.Sprintf("%s://%s/bigquery/v2", scheme, host)
}

// firstForwardedValue is the first element of a forwarded header, which a chain of proxies fills with a
// comma-separated list.
func firstForwardedValue(header string) string {
	first, _, _ := strings.Cut(header, ",")
	return strings.TrimSpace(first)
}

// clearDatasetOutputFields drops the fields that only the service sets, so a value that a caller sent is never
// stored. They are rebuilt when the dataset is read.
func clearDatasetOutputFields(dataset *bigqueryv2.Dataset) {
	dataset.Kind = ""
	dataset.Id = ""
	dataset.SelfLink = ""
	dataset.Etag = ""
	dataset.CreationTime = 0
	dataset.LastModifiedTime = 0
}

// nextModifiedTime is the time of a change: now, and always later than the previous change, so the etag differs.
func nextModifiedTime(previous int64) int64 {
	if now := time.Now().UnixMilli(); now > previous {
		return now
	}
	return previous + 1
}

// stampNewDataset sets the creation time and the first modified time of a dataset that is being inserted.
func stampNewDataset(dataset *bigqueryv2.Dataset) {
	clearDatasetOutputFields(dataset)
	dataset.CreationTime = time.Now().UnixMilli()
	dataset.LastModifiedTime = dataset.CreationTime
}

// patchedDataset applies the fields that a datasets.patch body sends to the current resource. A field the body leaves out
// stays as it was, and the location, the dataset reference and the creation time cannot change.
func patchedDataset(current bigqueryv2.Dataset, changes *bigqueryv2.Dataset, sent map[string]json.RawMessage) bigqueryv2.Dataset {
	if _, ok := sent["description"]; ok {
		current.Description = changes.Description
	}
	if _, ok := sent["friendlyName"]; ok {
		current.FriendlyName = changes.FriendlyName
	}
	if raw, ok := sent["labels"]; ok {
		current.Labels = mergedLabels(current.Labels, raw)
	}
	if _, ok := sent["access"]; ok {
		current.Access = changes.Access
	}
	if _, ok := sent["isCaseInsensitive"]; ok {
		current.IsCaseInsensitive = changes.IsCaseInsensitive
	}
	if _, ok := sent["maxTimeTravelHours"]; ok {
		current.MaxTimeTravelHours = changes.MaxTimeTravelHours
	}
	if _, ok := sent["satisfiesPzs"]; ok {
		current.SatisfiesPzs = changes.SatisfiesPzs
	}
	if _, ok := sent["defaultTableExpirationMs"]; ok {
		current.DefaultTableExpirationMs = changes.DefaultTableExpirationMs
	}
	if _, ok := sent["defaultPartitionExpirationMs"]; ok {
		current.DefaultPartitionExpirationMs = changes.DefaultPartitionExpirationMs
	}
	if _, ok := sent["defaultCollation"]; ok {
		current.DefaultCollation = changes.DefaultCollation
	}
	if _, ok := sent["defaultRoundingMode"]; ok {
		current.DefaultRoundingMode = changes.DefaultRoundingMode
	}
	if _, ok := sent["storageBillingModel"]; ok {
		current.StorageBillingModel = changes.StorageBillingModel
	}
	if _, ok := sent["defaultEncryptionConfiguration"]; ok {
		current.DefaultEncryptionConfiguration = changes.DefaultEncryptionConfiguration
	}
	if raw, ok := sent["resourceTags"]; ok {
		current.ResourceTags = mergedLabels(current.ResourceTags, raw)
	}
	if raw, ok := sent["externalDatasetReference"]; ok {
		current.ExternalDatasetReference = mergedObject(current.ExternalDatasetReference, raw)
	}
	if raw, ok := sent["externalCatalogDatasetOptions"]; ok {
		current.ExternalCatalogDatasetOptions = mergedObject(current.ExternalCatalogDatasetOptions, raw)
	}
	current.LastModifiedTime = nextModifiedTime(current.LastModifiedTime)
	return current
}

// mergedLabels applies a labels patch key by key with the semantics of mergedObject. The result is a new map.
func mergedLabels(current map[string]string, patch json.RawMessage) map[string]string {
	merged := mergedObject(&current, patch)
	if merged == nil {
		return nil
	}
	return *merged
}

// mergedObject applies a JSON object patch to the current value member by member: a null member is removed, a nested
// object merges the same way, and a null patch clears the value. A patch that is not an object changes nothing.
func mergedObject[T any](current *T, patch json.RawMessage) *T {
	if bytes.Equal(bytes.TrimSpace(patch), []byte("null")) {
		return nil
	}
	var changes map[string]json.RawMessage
	if err := json.Unmarshal(patch, &changes); err != nil || changes == nil {
		return current
	}
	base := map[string]json.RawMessage{}
	if current != nil {
		encoded, err := json.Marshal(current)
		if err != nil || json.Unmarshal(encoded, &base) != nil {
			return current
		}
	}
	merged, err := json.Marshal(mergedMembers(base, changes))
	if err != nil {
		return current
	}
	var result T
	if err := json.Unmarshal(merged, &result); err != nil {
		return current
	}
	return &result
}

// mergedMembers overlays changes on base, merging a changed object into the base object at its key, or into an empty one.
func mergedMembers(base, changes map[string]json.RawMessage) map[string]json.RawMessage {
	merged := make(map[string]json.RawMessage, len(base)+len(changes))
	maps.Copy(merged, base)
	for key, value := range changes {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			delete(merged, key)
			continue
		}
		var inner, existing map[string]json.RawMessage
		if json.Unmarshal(value, &inner) == nil && inner != nil {
			if json.Unmarshal(merged[key], &existing) != nil || existing == nil {
				existing = map[string]json.RawMessage{}
			}
			if encoded, err := json.Marshal(mergedMembers(existing, inner)); err == nil {
				merged[key] = encoded
				continue
			}
		}
		merged[key] = value
	}
	return merged
}

// replacedDataset is the resource that a datasets.update body makes of the current one. The dataset reference, the location,
// the creation time, and the output-only tags stay as stored.
func replacedDataset(current bigqueryv2.Dataset, changes *bigqueryv2.Dataset, projectID, datasetID string) bigqueryv2.Dataset {
	replaced := *changes
	clearDatasetOutputFields(&replaced)
	replaced.CreationTime = current.CreationTime
	replaced.LastModifiedTime = nextModifiedTime(current.LastModifiedTime)
	replaced.DatasetReference = &bigqueryv2.DatasetReference{ProjectId: projectID, DatasetId: datasetID}
	replaced.Location = current.Location
	replaced.LinkedDatasetSource = current.LinkedDatasetSource
	replaced.Tags = current.Tags
	return replaced
}

// applyUpdateMode limits what a write changes: UPDATE_METADATA leaves the access list alone, and UPDATE_ACL changes
// nothing but the access list. Any other mode changes everything the write sends.
func applyUpdateMode(current, changed bigqueryv2.Dataset, mode string) bigqueryv2.Dataset {
	switch mode {
	case "UPDATE_METADATA":
		changed.Access = current.Access
		return changed
	case "UPDATE_ACL":
		limited := current
		limited.Access = changed.Access
		limited.LastModifiedTime = changed.LastModifiedTime
		return limited
	default:
		return changed
	}
}

// etagMatches reports whether an If-Match header lists the current etag, or is absent. A strong or weak validator, with or
// without quotes, matches.
func etagMatches(header, etag string) bool {
	header = strings.TrimSpace(header)
	if header == "" || header == "*" {
		return true
	}
	for _, candidate := range strings.Split(header, ",") {
		candidate = strings.TrimPrefix(strings.TrimSpace(candidate), "W/")
		if strings.Trim(candidate, "\"") == etag {
			return true
		}
	}
	return false
}

// datasetEtag changes whenever the content or the modified time does, and not with the host a client reached the
// emulator at.
func datasetEtag(dataset bigqueryv2.Dataset, projectID, datasetID string) string {
	dataset.Etag, dataset.SelfLink, dataset.Id, dataset.Kind, dataset.DatasetReference = "", "", "", "", nil
	content, err := json.Marshal(&dataset)
	if err != nil {
		content = []byte(fmt.Sprintf("%d", dataset.LastModifiedTime))
	}
	sum := sha256.Sum256(append([]byte(projectID+":"+datasetID+":"), content...))
	return hex.EncodeToString(sum[:])[:22]
}

// fillDatasetResource sets the output fields that every dataset resource carries. It decorates a copy for a response
// and does not change what is stored.
func fillDatasetResource(dataset *bigqueryv2.Dataset, projectID, datasetID, baseURL string) {
	fillDatasetIdentity(dataset, projectID, datasetID)
	dataset.SelfLink = fmt.Sprintf("%s/projects/%s/datasets/%s", baseURL, projectID, datasetID)
	if dataset.CreationTime == 0 {
		dataset.CreationTime = legacyDatasetTime
	}
	if dataset.LastModifiedTime == 0 {
		dataset.LastModifiedTime = dataset.CreationTime
	}
	dataset.Etag = datasetEtag(*dataset, projectID, datasetID)
}

// fillDatasetIdentity sets the fields that a datasets.list entry shares with the full resource.
func fillDatasetIdentity(dataset *bigqueryv2.Dataset, projectID, datasetID string) {
	dataset.Kind = datasetKind
	dataset.Id = projectID + ":" + datasetID
	if dataset.Location == "" {
		dataset.Location = defaultDatasetLocation
	}
	dataset.DatasetReference = &bigqueryv2.DatasetReference{ProjectId: projectID, DatasetId: datasetID}
}
