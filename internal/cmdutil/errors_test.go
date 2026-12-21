package cmdutil

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/charmbracelet/log"
	"github.com/runware/runware-cli/internal/api/transport"
	"github.com/runware/runware-cli/internal/output"
	"gopkg.in/yaml.v3"
)

func runwareErrorFromRaw(t *testing.T, raw string) *transport.RunwareError {
	t.Helper()
	var re transport.RunwareError
	if err := json.Unmarshal([]byte(raw), &re); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}
	return &re
}

func TestPrintErrorStructuredOutput(t *testing.T) {
	fixtures := []struct {
		name string
		raw  string
	}{
		{
			name: "minimal",
			raw:  `{"code":"serverError","message":"internal error"}`,
		},
		{
			name: "validation constraints",
			raw:  `{"code":"invalidCustomHeight","message":"Invalid height.","parameter":"height","type":"integer","min":128,"max":2048,"multiplier":64}`,
		},
		{
			name: "allowed values",
			raw:  `{"code":"invalidParameter","message":"bad","parameter":"model","allowedValues":["a","b"]}`,
		},
	}

	logger := log.New(io.Discard)

	for _, tt := range fixtures {
		t.Run(tt.name+"/json", func(t *testing.T) {
			re := runwareErrorFromRaw(t, tt.raw)
			var buf bytes.Buffer
			PrintErrorTo(logger, &buf, output.FormatJSON, re)
			out := buf.String()

			var payload struct {
				Errors []map[string]any `json:"errors"`
			}
			if err := json.Unmarshal([]byte(out), &payload); err != nil {
				t.Fatalf("unmarshal stderr JSON: %v\noutput: %s", err, out)
			}
			if len(payload.Errors) != 1 {
				t.Fatalf("expected 1 error, got %d", len(payload.Errors))
			}

			var want map[string]any
			if err := json.Unmarshal([]byte(tt.raw), &want); err != nil {
				t.Fatalf("unmarshal want: %v", err)
			}
			if !mapsEqualJSON(t, payload.Errors[0], want) {
				t.Errorf("stderr error = %#v, want %#v", payload.Errors[0], want)
			}
		})

		t.Run(tt.name+"/yaml", func(t *testing.T) {
			re := runwareErrorFromRaw(t, tt.raw)
			var buf bytes.Buffer
			PrintErrorTo(logger, &buf, output.FormatYAML, re)
			out := buf.String()

			var payload struct {
				Errors []map[string]any `yaml:"errors"`
			}
			if err := yaml.Unmarshal([]byte(out), &payload); err != nil {
				t.Fatalf("unmarshal stderr YAML: %v\noutput: %s", err, out)
			}
			if len(payload.Errors) != 1 {
				t.Fatalf("expected 1 error, got %d", len(payload.Errors))
			}

			var want map[string]any
			if err := json.Unmarshal([]byte(tt.raw), &want); err != nil {
				t.Fatalf("unmarshal want: %v", err)
			}
			if !mapsEqualJSON(t, payload.Errors[0], want) {
				t.Errorf("stderr error = %#v, want %#v", payload.Errors[0], want)
			}
		})
	}
}

func TestPrintErrorNoAPIKeyJSON(t *testing.T) {
	logger := log.New(io.Discard)
	var buf bytes.Buffer
	PrintErrorTo(logger, &buf, output.FormatJSON, transport.ErrNoAPIKey)
	out := buf.String()

	var payload struct {
		Errors []map[string]any `json:"errors"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("unmarshal: %v\noutput: %s", err, out)
	}
	if len(payload.Errors) != 1 {
		t.Fatalf("expected 1 error, got %d", len(payload.Errors))
	}
	if payload.Errors[0]["code"] != "missingApiKey" {
		t.Errorf("code = %v", payload.Errors[0]["code"])
	}
	if payload.Errors[0]["message"] != "No API key configured" {
		t.Errorf("message = %v", payload.Errors[0]["message"])
	}
}

func TestPrintErrorGenericJSON(t *testing.T) {
	logger := log.New(io.Discard)
	var buf bytes.Buffer
	PrintErrorTo(logger, &buf, output.FormatJSON, errors.New("something broke"))
	out := buf.String()

	var payload struct {
		Errors []map[string]any `json:"errors"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("unmarshal: %v\noutput: %s", err, out)
	}
	if len(payload.Errors) != 1 || payload.Errors[0]["message"] != "something broke" {
		t.Errorf("unexpected payload: %#v", payload.Errors)
	}
}

func TestPrintErrorMsgPreservesAPIErrorMessage(t *testing.T) {
	const apiRaw = `{"code":"invalidCustomHeight","message":"Invalid height.","parameter":"height"}`
	re := runwareErrorFromRaw(t, apiRaw)

	logger := log.New(io.Discard)
	var buf bytes.Buffer
	PrintErrorMsgTo(logger, &buf, output.FormatJSON, "custom warning", re)
	out := buf.String()

	var payload struct {
		Message string           `json:"message"`
		Errors  []map[string]any `json:"errors"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("unmarshal: %v\noutput: %s", err, out)
	}
	if payload.Message != "custom warning" {
		t.Errorf("top-level message = %q, want %q", payload.Message, "custom warning")
	}
	if len(payload.Errors) != 1 {
		t.Fatalf("expected 1 error, got %d", len(payload.Errors))
	}
	if payload.Errors[0]["message"] != "Invalid height." {
		t.Errorf("API message overwritten: %v", payload.Errors[0]["message"])
	}
}

func mapsEqualJSON(t *testing.T, got, want map[string]any) bool {
	t.Helper()
	return reflect.DeepEqual(normalizeMapJSON(t, got), normalizeMapJSON(t, want))
}

func normalizeMapJSON(t *testing.T, m map[string]any) map[string]any {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal map: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("unmarshal map: %v", err)
	}
	return out
}

// printProblemTypeCase is an output format and whether PrintErrorTo should
// name the problem type in it.
type printProblemTypeCase struct {
	name            string
	format          output.Format
	wantProblemType bool
}

func TestPrintErrorProblemType(t *testing.T) {
	re := transport.CreateRunwareError("resourceNotFound", "app not found", transport.RunwareErrorDetails{StatusCode: 404})
	re.ProblemType = "https://docs.runware.ai/serverless/errors#not-found"

	for _, tc := range []printProblemTypeCase{
		{
			name:   "text leaves it out",
			format: output.FormatTable,
		},
		{
			name:            "json carries it",
			format:          output.FormatJSON,
			wantProblemType: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Text goes to the logger and structured output to w; capture both.
			var out bytes.Buffer
			PrintErrorTo(log.New(&out), &out, tc.format, re)
			if got := strings.Contains(out.String(), re.ProblemType); got != tc.wantProblemType {
				t.Errorf("output %q names the problem type: %v, want %v", out.String(), got, tc.wantProblemType)
			}
		})
	}
}

// structuredErrorsOutput is the shape of a structured error on stderr.
type structuredErrorsOutput struct {
	Errors []map[string]any `json:"errors" yaml:"errors"`
}

// TestPrintErrorConnectionLost: a request whose reply was lost prints the code,
// the task id and whether the task is async, which tells a script that
// "runware result" can read it, in every format, with the hint that wraps it.
func TestPrintErrorConnectionLost(t *testing.T) {
	const taskUUID = "7fbf4fc9-5b61-461c-84a4-1e496da4debb"
	err := fmt.Errorf("%w. If it was, wait for it with: runware result %s", &transport.ConnectionLostError{
		TaskUUID:       taskUUID,
		TaskType:       "imageInference",
		DeliveryMethod: "async",
	}, taskUUID)
	want := map[string]any{
		"code":           transport.ResponseLostCode,
		"deliveryMethod": "async",
		"message":        err.Error(),
		"taskType":       "imageInference",
		"taskUUID":       taskUUID,
	}

	for _, format := range []output.Format{output.FormatJSON, output.FormatYAML} {
		t.Run(string(format), func(t *testing.T) {
			var buf bytes.Buffer
			PrintErrorTo(log.New(io.Discard), &buf, format, err)

			var got structuredErrorsOutput
			unmarshal := json.Unmarshal
			if format == output.FormatYAML {
				unmarshal = yaml.Unmarshal
			}
			if uerr := unmarshal(buf.Bytes(), &got); uerr != nil {
				t.Fatalf("unmarshal: %v\noutput: %s", uerr, buf.String())
			}
			if len(got.Errors) != 1 || !reflect.DeepEqual(got.Errors[0], want) {
				t.Errorf("errors = %#v, want one %#v", got.Errors, want)
			}
		})
	}

	t.Run("text", func(t *testing.T) {
		var buf bytes.Buffer
		PrintErrorTo(log.New(&buf), io.Discard, output.FormatTable, err)
		for _, part := range []string{"code=" + transport.ResponseLostCode, "deliveryMethod=async", "taskUUID=" + taskUUID, "runware result " + taskUUID} {
			if !strings.Contains(buf.String(), part) {
				t.Errorf("log line %q lacks %q", buf.String(), part)
			}
		}
	})
}

// TestPrintErrorScopeForbidden: a valid key without Serverless access is told
// so on any command, not sent to check its credentials, in the text format,
// and after the line of an explained error.
func TestPrintErrorScopeForbidden(t *testing.T) {
	re := transport.CreateRunwareError("forbidden", "This API key does not have the serverless scope", transport.RunwareErrorDetails{StatusCode: 403})
	re.ProblemType = "https://docs.runware.ai/serverless/errors#scope-forbidden"

	for name, err := range map[string]error{
		"plain":     re,
		"explained": fmt.Errorf("%w", explainedTestError{line: "read the Volume's files", cause: re}),
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer

			PrintErrorTo(log.New(&out), &out, output.FormatTable, err)

			printed := out.String()
			if !strings.Contains(printed, "Give the API key Serverless access") || strings.Contains(printed, "Authentication failed") {
				t.Fatalf("printed %q, want the fix for Serverless access and no authentication hint", printed)
			}
			if name == "explained" && (!strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(printed, "ERRO")), "read the Volume's files") || strings.Contains(printed, "has no Serverless access")) {
				t.Fatalf("printed %q, want the explained line first and the reason said once", printed)
			}
			if name == "plain" && !strings.Contains(printed, "This API key has no Serverless access.") {
				t.Fatalf("printed %q, want the reason", printed)
			}
		})
	}
}

func TestPrintErrorOtherForbiddenKeepsTheAuthHint(t *testing.T) {
	re := transport.CreateRunwareError("forbidden", "This API key cannot access this environment", transport.RunwareErrorDetails{StatusCode: 403})
	re.ProblemType = "https://docs.runware.ai/serverless/errors#environment-forbidden"
	var out bytes.Buffer

	PrintErrorTo(log.New(&out), &out, output.FormatTable, re)

	if printed := out.String(); !strings.Contains(printed, "Authentication failed") {
		t.Fatalf("printed %q, want the authentication hint", printed)
	}
}

// explainedTestError is an ExplainedError wrapping cause.
type explainedTestError struct {
	line  string
	cause error
}

func (e explainedTestError) Error() string { return e.line }
func (e explainedTestError) Unwrap() error { return e.cause }
func (explainedTestError) Explained()      {}

// TestPrintErrorAuthHintPointsAtTheKeysAccess: a refused key may be valid for
// another part of the platform, so the hint sends the user to see what the
// key may access, which auth status shows.
func TestPrintErrorAuthHintPointsAtTheKeysAccess(t *testing.T) {
	re := transport.CreateRunwareError("unauthorized", "invalid key", transport.RunwareErrorDetails{StatusCode: 401})
	var out bytes.Buffer

	PrintErrorTo(log.New(&out), &out, output.FormatTable, re)

	if printed := out.String(); !strings.Contains(printed, "runware auth status") || !strings.Contains(printed, "what it may access") {
		t.Fatalf("printed %q, want the hint to check what the key may access", printed)
	}
}
