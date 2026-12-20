package server

import (
	"testing"

	bigqueryv2 "google.golang.org/api/bigquery/v2"
)

// Two changes that land in the same millisecond must not share an etag: a client that compares etags to detect a
// change would take the second for the first.
func TestEtagCoversTheContentAsWellAsTheModifiedTime(t *testing.T) {
	first := bigqueryv2.Dataset{LastModifiedTime: 100, CreationTime: 50, Description: "first"}
	second := bigqueryv2.Dataset{LastModifiedTime: 100, CreationTime: 50, Description: "second"}

	fillDatasetResource(&first, "test", "d", "http://host/bigquery/v2")
	fillDatasetResource(&second, "test", "d", "http://host/bigquery/v2")

	if first.Etag == second.Etag {
		t.Errorf("different content shares the etag %q", first.Etag)
	}
}

func TestEtagIsStableForTheSameContent(t *testing.T) {
	first := bigqueryv2.Dataset{LastModifiedTime: 100, CreationTime: 50, Labels: map[string]string{"a": "1", "b": "2"}}
	second := bigqueryv2.Dataset{LastModifiedTime: 100, CreationTime: 50, Labels: map[string]string{"b": "2", "a": "1"}}

	fillDatasetResource(&first, "test", "d", "http://one/bigquery/v2")
	fillDatasetResource(&second, "test", "d", "http://two/bigquery/v2")

	if first.Etag != second.Etag {
		t.Errorf("the same content has etags %q and %q", first.Etag, second.Etag)
	}
}

func TestEtagDoesNotDependOnTheStoredDatasetReference(t *testing.T) {
	first := bigqueryv2.Dataset{LastModifiedTime: 100, CreationTime: 50, DatasetReference: &bigqueryv2.DatasetReference{ProjectId: "test", DatasetId: "d"}}
	second := bigqueryv2.Dataset{LastModifiedTime: 100, CreationTime: 50, DatasetReference: &bigqueryv2.DatasetReference{ProjectId: "other", DatasetId: "d"}}

	fillDatasetResource(&first, "test", "d", "http://host/bigquery/v2")
	fillDatasetResource(&second, "test", "d", "http://host/bigquery/v2")

	if first.Etag != second.Etag {
		t.Errorf("the etag follows the stored reference: %q vs %q", first.Etag, second.Etag)
	}
}

// A dataset stored without times must report the same times after a restart, or a client sees it change on every start.
func TestDatasetWithoutTimesGetsAFixedCreationTime(t *testing.T) {
	dataset := bigqueryv2.Dataset{}

	fillDatasetResource(&dataset, "test", "d", "http://host/bigquery/v2")

	if dataset.CreationTime != legacyDatasetTime || dataset.LastModifiedTime != legacyDatasetTime {
		t.Errorf("creationTime %d, lastModifiedTime %d, want the fixed %d", dataset.CreationTime, dataset.LastModifiedTime, legacyDatasetTime)
	}
}
