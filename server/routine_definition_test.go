package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/bigquery"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"

	"github.com/goccy/bigquery-emulator/server"
	"github.com/goccy/bigquery-emulator/types"
)

func routineTestClient(t *testing.T, ctx context.Context) *bigquery.Client {
	t.Helper()
	bqServer, err := server.New(server.TempStorage)
	if err != nil {
		t.Fatal(err)
	}
	if err := bqServer.Load(server.StructSource(types.NewProject("test", types.NewDataset("dataset1")))); err != nil {
		t.Fatal(err)
	}
	if err := bqServer.SetProject("test"); err != nil {
		t.Fatal(err)
	}
	testServer := bqServer.TestServer()
	t.Cleanup(func() {
		testServer.Close()
		bqServer.Stop(ctx)
	})
	client, err := bigquery.NewClient(ctx, "test", option.WithEndpoint(testServer.URL), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	return client
}

// A body that ends in a line comment must not swallow the parenthesis that closes the function definition.
func TestRoutineBodyEndingInALineComment(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client := routineTestClient(t, ctx)

	if err := client.Dataset("dataset1").Routine("triple").Create(ctx, &bigquery.RoutineMetadata{
		Type:      "SCALAR_FUNCTION",
		Language:  "SQL",
		Body:      "x * 3\n-- the closing parenthesis follows this comment",
		Arguments: []*bigquery.RoutineArgument{{Name: "x", DataType: &bigquery.StandardSQLDataType{TypeKind: "INT64"}}},
	}); err != nil {
		t.Fatalf("create routine: %+v", err)
	}

	it, err := client.Query("SELECT dataset1.triple(2)").Read(ctx)
	if err != nil {
		t.Fatalf("query: %+v", err)
	}
	var row []bigquery.Value
	if err := it.Next(&row); err != nil {
		t.Fatal(err)
	}
	if got, ok := row[0].(int64); !ok || got != 6 {
		t.Fatalf("expected 6, got %v", row[0])
	}
	if err := it.Next(&row); err != iterator.Done {
		t.Fatalf("expected one row, got more (err %v)", err)
	}
}

// A routine the emulator cannot run is a client error, so a caller does not retry it.
func TestJavaScriptRoutineIsRejectedAsInvalid(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client := routineTestClient(t, ctx)

	err := client.Dataset("dataset1").Routine("js").Create(ctx, &bigquery.RoutineMetadata{
		Type:      "SCALAR_FUNCTION",
		Language:  "JAVASCRIPT",
		Body:      "return x;",
		Arguments: []*bigquery.RoutineArgument{{Name: "x", DataType: &bigquery.StandardSQLDataType{TypeKind: "INT64"}}},
	})
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected an API error, got %v", err)
	}
	if apiErr.Code != 400 {
		t.Fatalf("expected status 400, got %d: %v", apiErr.Code, apiErr)
	}
}

func TestRoutineWithAnUnknownTypeIsRejectedAsInvalid(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client := routineTestClient(t, ctx)

	err := client.Dataset("dataset1").Routine("odd").Create(ctx, &bigquery.RoutineMetadata{
		Type:     "NOT_A_TYPE",
		Language: "SQL",
		Body:     "1",
	})
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != 400 {
		t.Fatalf("expected a 400 API error, got %v", err)
	}
}

func TestRoutineWithABodyThatDoesNotParseIsRejectedAsInvalid(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client := routineTestClient(t, ctx)

	err := client.Dataset("dataset1").Routine("broken").Create(ctx, &bigquery.RoutineMetadata{
		Type:      "SCALAR_FUNCTION",
		Language:  "SQL",
		Body:      "x +",
		Arguments: []*bigquery.RoutineArgument{{Name: "x", DataType: &bigquery.StandardSQLDataType{TypeKind: "INT64"}}},
	})
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != 400 {
		t.Fatalf("expected a 400 API error, got %v", err)
	}
}

func TestRoutineWithoutALanguageIsSQL(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client := routineTestClient(t, ctx)

	if err := client.Dataset("dataset1").Routine("plain").Create(ctx, &bigquery.RoutineMetadata{
		Type: "SCALAR_FUNCTION",
		Body: "1",
	}); err != nil {
		t.Fatalf("create a routine with no language: %+v", err)
	}
}

func TestInvalidRoutineRequestsAreRejectedAsInvalid(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client := routineTestClient(t, ctx)
	int64Type := &bigquery.StandardSQLDataType{TypeKind: "INT64"}

	cases := map[string]struct {
		id       string
		metadata *bigquery.RoutineMetadata
	}{
		"no body":          {"nobody", &bigquery.RoutineMetadata{Type: "SCALAR_FUNCTION", Language: "SQL", Arguments: []*bigquery.RoutineArgument{{Name: "x", DataType: int64Type}}}},
		"unnamed argument": {"unnamed", &bigquery.RoutineMetadata{Type: "SCALAR_FUNCTION", Language: "SQL", Body: "1", Arguments: []*bigquery.RoutineArgument{{DataType: int64Type}}}},
		"untyped argument": {"untyped", &bigquery.RoutineMetadata{Type: "SCALAR_FUNCTION", Language: "SQL", Body: "1", Arguments: []*bigquery.RoutineArgument{{Name: "x"}}}},
		"bad identifier":   {"bad`id", &bigquery.RoutineMetadata{Type: "SCALAR_FUNCTION", Language: "SQL", Body: "1"}},
	}
	for name, c := range cases {
		err := client.Dataset("dataset1").Routine(c.id).Create(ctx, c.metadata)
		var apiErr *googleapi.Error
		if !errors.As(err, &apiErr) || apiErr.Code != 400 {
			t.Errorf("%s: expected a 400 API error, got %v", name, err)
		}
	}
}

func startRoutineServer(t *testing.T) string {
	t.Helper()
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
		bqServer.Stop(context.Background())
	})
	return testServer.URL + "/bigquery/v2/projects/test/datasets/dataset1/routines"
}

func TestRoutineWithANullArgumentIsRejectedAsInvalid(t *testing.T) {
	body := `{"routineReference": {"projectId": "test", "datasetId": "dataset1", "routineId": "r"},
		"routineType": "SCALAR_FUNCTION", "language": "SQL", "definitionBody": "1", "arguments": [null]}`
	resp, err := http.Post(startRoutineServer(t), "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status %d, want 400", resp.StatusCode)
	}
}

func TestRoutinesInsertRejectsAnInvalidDefinition(t *testing.T) {
	endpoint := startRoutineServer(t)
	ref := `"routineReference": {"projectId": "test", "datasetId": "dataset1", "routineId": "f"}`
	arg := func(name, kind string) string {
		return `"arguments": [{"name": ` + name + `, "dataType": {"typeKind": ` + kind + `}}]`
	}
	cases := map[string]string{
		"no reference":       `{"routineType": "SCALAR_FUNCTION", "definitionBody": "1"}`,
		"other dataset":      `{"routineReference": {"projectId": "test", "datasetId": "other", "routineId": "f"}, "routineType": "SCALAR_FUNCTION", "definitionBody": "1"}`,
		"other project":      `{"routineReference": {"projectId": "elsewhere", "datasetId": "dataset1", "routineId": "f"}, "routineType": "SCALAR_FUNCTION", "definitionBody": "1"}`,
		"injected arg name":  "{" + ref + `, "routineType": "SCALAR_FUNCTION", "definitionBody": "1", ` + arg(`"x INT64) AS (1); DROP TABLE t; --"`, `"INT64"`) + "}",
		"injected type kind": "{" + ref + `, "routineType": "SCALAR_FUNCTION", "definitionBody": "1", ` + arg(`"x"`, `"INT64) AS (1); --"`) + "}",
		"injected return":    "{" + ref + `, "routineType": "SCALAR_FUNCTION", "definitionBody": "1", "returnType": {"typeKind": "INT64 AS (1); --"}}`,
		"bad routine id":     `{"routineReference": {"projectId": "test", "datasetId": "dataset1", "routineId": "f\\"}, "routineType": "SCALAR_FUNCTION", "definitionBody": "1"}`,
	}
	for name, body := range cases {
		if status := requestStatus(t, http.MethodPost, endpoint, body, nil); status != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, status)
		}
	}
	valid := "{" + ref + `, "routineType": "SCALAR_FUNCTION", "definitionBody": "x + 1", "returnType": {"typeKind": "INT64"}, ` + arg(`"x"`, `"INT64"`) + "}"
	if status := requestStatus(t, http.MethodPost, endpoint, valid, nil); status != http.StatusOK {
		t.Errorf("valid routine: status %d, want 200", status)
	}
}

func TestRoutineWithRemoteFunctionOptionsIsRejectedAsUnsupported(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client := routineTestClient(t, ctx)

	err := client.Dataset("dataset1").Routine("remote").Create(ctx, &bigquery.RoutineMetadata{
		Type:                  "SCALAR_FUNCTION",
		RemoteFunctionOptions: &bigquery.RemoteFunctionOptions{Endpoint: "https://example.test/fn"},
	})
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != 400 || !strings.Contains(apiErr.Message, "remote") {
		t.Fatalf("expected a 400 that names remote functions, got %v", err)
	}
}

func TestRoutineThatCallsAnUnknownFunctionIsRejectedAsInvalid(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client := routineTestClient(t, ctx)

	err := client.Dataset("dataset1").Routine("calls").Create(ctx, &bigquery.RoutineMetadata{
		Type:      "SCALAR_FUNCTION",
		Language:  "SQL",
		Body:      "no_such_function(x)",
		Arguments: []*bigquery.RoutineArgument{{Name: "x", DataType: &bigquery.StandardSQLDataType{TypeKind: "INT64"}}},
	})
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != 400 {
		t.Fatalf("expected a 400 API error, got %v", err)
	}
}

// postRoutine inserts a routine through the HTTP endpoint and returns the status code.
func postRoutine(t *testing.T, endpoint, routineID, body, returnType, argType string) int {
	t.Helper()
	payload := `{"routineReference": {"projectId": "test", "datasetId": "dataset1", "routineId": "` + routineID + `"},
		"routineType": "SCALAR_FUNCTION", "language": "SQL", "definitionBody": ` + body + `,
		"arguments": [{"name": "x", "dataType": ` + argType + `}], "returnType": ` + returnType + `}`
	resp, err := http.Post(endpoint, "application/json", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

// queryFirstCell runs a query through the HTTP endpoint and returns the first cell of the first row as JSON.
func queryFirstCell(t *testing.T, endpoint, query string) string {
	t.Helper()
	queryURL := strings.TrimSuffix(endpoint, "/datasets/dataset1/routines") + "/queries"
	payload, err := json.Marshal(map[string]any{"query": query, "useLegacySql": false})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(queryURL, "application/json", strings.NewReader(string(payload)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Rows []struct {
			F []json.RawMessage `json:"f"`
		} `json:"rows"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || len(out.Rows) == 0 || len(out.Rows[0].F) == 0 {
		t.Fatalf("query %q: status %d, rows %+v", query, resp.StatusCode, out.Rows)
	}
	return string(out.Rows[0].F[0])
}

func TestRoutinesWithCompositeTypesAreAcceptedAndWork(t *testing.T) {
	endpoint := startRoutineServer(t)
	const (
		arrayType  = `{"typeKind": "ARRAY", "arrayElementType": {"typeKind": "INT64"}}`
		structType = `{"typeKind": "STRUCT", "structType": {"fields": [{"name": "a", "type": {"typeKind": "INT64"}}, {"name": "b", "type": {"typeKind": "ARRAY", "arrayElementType": {"typeKind": "STRING"}}}]}}`
		rangeType  = `{"typeKind": "RANGE", "rangeElementType": {"typeKind": "DATE"}}`
	)
	cases := []struct {
		id, body, argType, returnType, query, want string
	}{
		{"arr", `"ARRAY(SELECT v * 2 FROM UNNEST(x) AS v)"`, arrayType, arrayType, "SELECT ARRAY_LENGTH(dataset1.arr([1, 2, 3]))", `{"v":"3"}`},
		{"str", `"STRUCT(x.a + 1 AS a, x.b AS b)"`, structType, structType, "SELECT dataset1.str(STRUCT(1 AS a, ['p'] AS b)).a", `{"v":"2"}`},
		{"rng", `"x"`, rangeType, rangeType, "SELECT RANGE_CONTAINS(dataset1.rng(RANGE(DATE '2024-01-01', DATE '2024-02-01')), DATE '2024-01-15')", `{"v":"true"}`},
	}
	for _, c := range cases {
		if status := postRoutine(t, endpoint, c.id, c.body, c.returnType, c.argType); status != http.StatusOK {
			t.Errorf("%s: insert status %d, want 200", c.id, status)
			continue
		}
		if got := queryFirstCell(t, endpoint, c.query); got != c.want {
			t.Errorf("%s: got %s, want %s", c.id, got, c.want)
		}
	}
}

func TestRoutinesWithInvalidNestedTypesAreRejectedAsInvalid(t *testing.T) {
	endpoint := startRoutineServer(t)
	cases := map[string]string{
		"array_without_element":  `{"typeKind": "ARRAY"}`,
		"array_of_unknown":       `{"typeKind": "ARRAY", "arrayElementType": {"typeKind": "NOT_A_TYPE"}}`,
		"array_of_array":         `{"typeKind": "ARRAY", "arrayElementType": {"typeKind": "ARRAY", "arrayElementType": {"typeKind": "INT64"}}}`,
		"struct_without_fields":  `{"typeKind": "STRUCT"}`,
		"struct_bad_field_name":  `{"typeKind": "STRUCT", "structType": {"fields": [{"name": "a b", "type": {"typeKind": "INT64"}}]}}`,
		"struct_field_no_type":   `{"typeKind": "STRUCT", "structType": {"fields": [{"name": "a"}]}}`,
		"struct_field_bad_type":  `{"typeKind": "STRUCT", "structType": {"fields": [{"name": "a", "type": {"typeKind": "NOPE"}}]}}`,
		"range_without_element":  `{"typeKind": "RANGE"}`,
		"range_of_int":           `{"typeKind": "RANGE", "rangeElementType": {"typeKind": "INT64"}}`,
		"range_of_unknown":       `{"typeKind": "RANGE", "rangeElementType": {"typeKind": "NOPE"}}`,
		"range_date_array":       `{"typeKind": "RANGE", "rangeElementType": {"typeKind": "DATE", "arrayElementType": {"typeKind": "INT64"}}}`,
		"scalar_with_array_part": `{"typeKind": "INT64", "arrayElementType": {"typeKind": "INT64"}}`,
	}
	for id, dataType := range cases {
		if status := postRoutine(t, endpoint, id+"_arg", `"1"`, `{"typeKind": "INT64"}`, dataType); status != http.StatusBadRequest {
			t.Errorf("%s as an argument: status %d, want 400", id, status)
		}
		if status := postRoutine(t, endpoint, id+"_ret", `"1"`, dataType, `{"typeKind": "INT64"}`); status != http.StatusBadRequest {
			t.Errorf("%s as a return type: status %d, want 400", id, status)
		}
	}
}

func TestRoutinesInsertRejectsAnEmptyRoutineID(t *testing.T) {
	if status := postRoutine(t, startRoutineServer(t), "", `"1"`, `{"typeKind": "INT64"}`, `{"typeKind": "INT64"}`); status != http.StatusBadRequest {
		t.Errorf("status %d, want 400", status)
	}
}

func TestRoutinesWithReservedWordNamesAreAcceptedAndWork(t *testing.T) {
	endpoint := startRoutineServer(t)
	const structType = `{"typeKind": "STRUCT", "structType": {"fields": [{"name": "range", "type": {"typeKind": "INT64"}}]}}`
	definitionBody, err := json.Marshal("\x60order\x60 + x.\x60range\x60")
	if err != nil {
		t.Fatal(err)
	}
	payload := `{"routineReference": {"projectId": "test", "datasetId": "dataset1", "routineId": "reserved"},
		"routineType": "SCALAR_FUNCTION", "language": "SQL", "definitionBody": ` + string(definitionBody) + `,
		"arguments": [{"name": "order", "dataType": {"typeKind": "INT64"}}, {"name": "x", "dataType": ` + structType + `}],
		"returnType": {"typeKind": "INT64"}}`
	resp, err := http.Post(endpoint, "application/json", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("insert status %d, want 200", resp.StatusCode)
	}
	if got := queryFirstCell(t, endpoint, "SELECT dataset1.reserved(1, STRUCT(2 AS \x60range\x60))"); got != `{"v":"3"}` {
		t.Errorf("got %s, want 3", got)
	}
}

func TestRoutineWithAnUnnamedStructFieldIsAcceptedAndWorks(t *testing.T) {
	endpoint := startRoutineServer(t)
	const structType = `{"typeKind": "STRUCT", "structType": {"fields": [{"type": {"typeKind": "INT64"}}]}}`
	payload := `{"routineReference": {"projectId": "test", "datasetId": "dataset1", "routineId": "unnamed"},
		"routineType": "SCALAR_FUNCTION", "language": "SQL", "definitionBody": "7",
		"arguments": [{"name": "x", "dataType": ` + structType + `}],
		"returnType": {"typeKind": "INT64"}}`
	resp, err := http.Post(endpoint, "application/json", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("insert status %d, want 200", resp.StatusCode)
	}
	if got := queryFirstCell(t, endpoint, "SELECT dataset1.unnamed(STRUCT(5))"); got != `{"v":"7"}` {
		t.Errorf("got %s, want 7", got)
	}
}
