package serverless

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	serverlessapi "github.com/runware/runware-cli/internal/api/serverless"
	"github.com/runware/runware-cli/internal/output"
)

const gpuTypesBody = `{"data":[` +
	`{"id":"h100","name":"H100","memory":"80 GB HBM","availability":"available","multiGpuSupport":true,"gpusPerWorker":[1,8],"regions":["eu","na"],"pricing":{"perSecond":"0.000767"}},` +
	`{"id":"l4","name":"L4","memory":"24 GB","availability":"limited","multiGpuSupport":false,"gpusPerWorker":[1],"regions":[],"pricing":{"perSecond":"0.000100"}},` +
	`{"id":"a10","name":"A10","memory":"24 GB","availability":"available","multiGpuSupport":false,"gpusPerWorker":[1],"pricing":{"perSecond":"0.000200"}}` +
	`]}`

func TestGPUTypesTableShowsRegions(t *testing.T) {
	gpus := gpuTypesResult{
		{
			Id:      "h100",
			Regions: []string{"eu", "na"},
		},
		{
			Id:      "l4",
			Regions: []string{},
		},
		{Id: "omitted"},
	}
	headers := gpus.Headers()
	wantHeaders := []string{colID, colName, "Memory", "Availability", colRegions, "Price ($/GPU/s)"}
	if !reflect.DeepEqual(headers, wantHeaders) {
		t.Fatalf("headers = %v, want %v", headers, wantHeaders)
	}
	col := slices.Index(headers, colRegions)
	want := []string{"eu, na", noValue, servingVersionUnknown}
	for i, row := range gpus.Rows() {
		if len(row) != len(headers) {
			t.Fatalf("row %d has %d cells for %d headers", i, len(row), len(headers))
		}
		if row[col] != want[i] {
			t.Errorf("%s regions = %v, want %q", gpus[i].Id, row[col], want[i])
		}
	}
}

func TestGPUsCommandPrintsRegions(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/gpu-types" {
			t.Errorf("unexpected %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, gpuTypesBody)
	})

	table := runServerlessFormatted(t, handler, nil, output.FormatTable, testGPUsCommand)
	if table.err != nil {
		t.Fatal(table.err)
	}
	for _, want := range []string{strings.ToUpper(colRegions), "eu, na", servingVersionUnknown} {
		if !strings.Contains(table.stdout, want) {
			t.Fatalf("table output lacks %q:\n%s", want, table.stdout)
		}
	}

	js := runServerlessFormatted(t, handler, nil, output.FormatJSON, testGPUsCommand)
	if js.err != nil {
		t.Fatal(js.err)
	}
	var got []serverlessapi.GpuType
	if err := json.Unmarshal([]byte(js.stdout), &got); err != nil {
		t.Fatalf("json output: %v\n%s", err, js.stdout)
	}
	if len(got) != 3 || !reflect.DeepEqual(got[0].Regions, []string{"eu", "na"}) || got[1].Regions == nil || len(got[1].Regions) != 0 || got[2].Regions != nil {
		t.Fatalf("json regions = %+v, want [eu na], an empty list and none", got)
	}
}
