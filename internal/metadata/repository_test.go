package metadata

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	bigqueryv2 "google.golang.org/api/bigquery/v2"
)

func newTestRepository(t *testing.T) *Repository {
	t.Helper()
	db, err := sql.Open("googlesqlite", fmt.Sprintf("file:%s?cache=shared", filepath.Join(t.TempDir(), "metadata.db")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	repo, err := NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

func inTransaction(t *testing.T, repo *Repository, change func(tx *sql.Tx) error) {
	t.Helper()
	ctx := context.Background()
	conn, err := repo.getConnection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := change(tx); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func storedDataset(t *testing.T, repo *Repository, datasetID string) *Dataset {
	t.Helper()
	dataset, err := repo.FindDataset(context.Background(), "project", datasetID)
	if err != nil {
		t.Fatal(err)
	}
	if dataset == nil {
		t.Fatalf("dataset %s is not stored", datasetID)
	}
	return dataset
}

func addTestDataset(t *testing.T, repo *Repository, datasetID string) {
	t.Helper()
	content := &bigqueryv2.Dataset{Description: "original"}
	inTransaction(t, repo, func(tx *sql.Tx) error {
		return repo.AddDataset(context.Background(), tx, NewDataset(repo, "project", datasetID, content, nil, nil, nil))
	})
}

func describeDataset(t *testing.T, repo *Repository, dataset *Dataset, description string) {
	t.Helper()
	changed := *dataset.Content()
	changed.Description = description
	inTransaction(t, repo, func(tx *sql.Tx) error {
		return repo.UpdateDatasetContent(context.Background(), tx, dataset.ProjectID, dataset.ID, &changed)
	})
}

func TestUpdateDatasetContentStoresTheResourceAndLeavesTheLoadedDatasetAlone(t *testing.T) {
	repo := newTestRepository(t)
	addTestDataset(t, repo, "dataset")
	loaded := storedDataset(t, repo, "dataset")

	describeDataset(t, repo, loaded, "changed")

	if got := storedDataset(t, repo, "dataset").Content().Description; got != "changed" {
		t.Errorf("stored description = %q, want %q", got, "changed")
	}
	if got := loaded.Content().Description; got != "original" {
		t.Errorf("loaded description = %q, want %q", got, "original")
	}
}

func TestUpdateDatasetContentReportsADatasetThatIsNotStored(t *testing.T) {
	repo := newTestRepository(t)
	addTestDataset(t, repo, "dataset")
	loaded := storedDataset(t, repo, "dataset")
	inTransaction(t, repo, func(tx *sql.Tx) error {
		return repo.DeleteDataset(context.Background(), tx, loaded)
	})

	inTransaction(t, repo, func(tx *sql.Tx) error {
		err := repo.UpdateDatasetContent(context.Background(), tx, loaded.ProjectID, loaded.ID, &bigqueryv2.Dataset{Description: "stale"})
		if !errors.Is(err, ErrDatasetNotFound) {
			t.Errorf("UpdateDatasetContent error = %v, want ErrDatasetNotFound", err)
		}
		return nil
	})
}

func TestFindDatasetContentInTxReadsTheResourceWithoutTheChildren(t *testing.T) {
	repo := newTestRepository(t)
	addTestDataset(t, repo, "dataset")

	inTransaction(t, repo, func(tx *sql.Tx) error {
		content, err := repo.FindDatasetContentInTx(context.Background(), tx, "project", "dataset")
		if err != nil || content == nil || content.Description != "original" {
			t.Errorf("FindDatasetContentInTx = %+v, %v", content, err)
		}
		missing, err := repo.FindDatasetContentInTx(context.Background(), tx, "project", "absent")
		if err != nil || missing != nil {
			t.Errorf("FindDatasetContentInTx of an absent dataset = %+v, %v; want nil, nil", missing, err)
		}
		return nil
	})
}

// A content update leaves the table, model, and routine id columns as they are, so a dataset loaded before a child
// change cannot overwrite them.
func TestUpdateDatasetContentLeavesTheChildIDColumnsAlone(t *testing.T) {
	repo := newTestRepository(t)
	content := &bigqueryv2.Dataset{Description: "original"}
	table := NewTable(repo, "project", "dataset", "table", map[string]interface{}{})
	inTransaction(t, repo, func(tx *sql.Tx) error {
		return repo.AddDataset(context.Background(), tx, NewDataset(repo, "project", "dataset", content, []*Table{table}, nil, nil))
	})
	stale := storedDataset(t, repo, "dataset")

	describeDataset(t, repo, stale, "changed")

	inTransaction(t, repo, func(tx *sql.Tx) error {
		var tableIDs []interface{}
		if err := tx.QueryRow("SELECT tableIDs FROM datasets WHERE projectID = 'project' AND id = 'dataset'").Scan(&tableIDs); err != nil {
			return err
		}
		if len(tableIDs) != 1 || tableIDs[0] != "table" {
			t.Errorf("stored tableIDs = %v, want [table]", tableIDs)
		}
		return nil
	})
}

// A panic while AddTable or DeleteModel changes the dataset releases the dataset lock.
func TestDatasetChildChangesReleaseTheLockOnPanic(t *testing.T) {
	repo := newTestRepository(t)
	changes := map[string]func(d *Dataset){
		"AddTable": func(d *Dataset) {
			_ = d.AddTable(context.Background(), nil, NewTable(repo, "project", "dataset", "table", map[string]interface{}{}))
		},
		"DeleteModel": func(d *Dataset) {
			_ = d.DeleteModel(context.Background(), nil, "model")
		},
	}
	for name, change := range changes {
		model := NewModel(repo, "project", "dataset", "model", map[string]interface{}{})
		dataset := NewDataset(repo, "project", "dataset", &bigqueryv2.Dataset{}, nil, []*Model{model}, nil)
		func() {
			defer func() { _ = recover() }()
			change(dataset)
		}()
		if !dataset.mu.TryLock() {
			t.Errorf("%s left the dataset lock held after a panic", name)
		}
	}
}

func TestAddTableKeepsAResourceChangeStoredAfterTheDatasetWasLoaded(t *testing.T) {
	repo := newTestRepository(t)
	addTestDataset(t, repo, "dataset")
	loaded := storedDataset(t, repo, "dataset")
	describeDataset(t, repo, storedDataset(t, repo, "dataset"), "changed")

	inTransaction(t, repo, func(tx *sql.Tx) error {
		return loaded.AddTable(context.Background(), tx, NewTable(repo, "project", "dataset", "table", map[string]interface{}{}))
	})

	stored := storedDataset(t, repo, "dataset")
	if got := stored.Content().Description; got != "changed" {
		t.Errorf("description after AddTable = %q, want %q", got, "changed")
	}
	if stored.Table("table") == nil {
		t.Error("AddTable did not store the table")
	}
}

func TestAddTableForgetsTheTableWhenStoringTheChildIDsFails(t *testing.T) {
	repo := newTestRepository(t)
	addTestDataset(t, repo, "dataset")
	dataset := storedDataset(t, repo, "dataset")
	ctx := context.Background()
	conn, err := repo.getConnection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DROP TABLE datasets"); err != nil {
		t.Fatal(err)
	}

	if err := dataset.AddTable(ctx, tx, NewTable(repo, "project", "dataset", "table", map[string]interface{}{})); err == nil {
		t.Fatal("AddTable succeeded although the child IDs could not be stored")
	}
	if dataset.Table("table") != nil {
		t.Error("the dataset still holds a table whose store failed")
	}
}

func TestDeleteModelKeepsAResourceChangeStoredAfterTheDatasetWasLoaded(t *testing.T) {
	repo := newTestRepository(t)
	addTestDataset(t, repo, "dataset")
	inTransaction(t, repo, func(tx *sql.Tx) error {
		return repo.AddModel(context.Background(), tx, NewModel(repo, "project", "dataset", "model", map[string]interface{}{}))
	})
	loaded := storedDataset(t, repo, "dataset")
	describeDataset(t, repo, storedDataset(t, repo, "dataset"), "changed")

	inTransaction(t, repo, func(tx *sql.Tx) error {
		return loaded.DeleteModel(context.Background(), tx, "model")
	})

	stored := storedDataset(t, repo, "dataset")
	if got := stored.Content().Description; got != "changed" {
		t.Errorf("description after DeleteModel = %q, want %q", got, "changed")
	}
	if stored.Model("model") != nil {
		t.Error("DeleteModel did not delete the model")
	}
}
