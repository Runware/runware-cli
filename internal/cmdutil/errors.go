package cmdutil

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/charmbracelet/log"
	"github.com/runware/runware-cli/internal/api/transport"
	"github.com/runware/runware-cli/internal/output"
	"gopkg.in/yaml.v3"
)

const (
	fieldMessage     = "message"
	fieldProblemType = "problemType"

	// scopeForbiddenSuffix ends the problem type the Serverless API sends
	// for a valid API key without Serverless access.
	scopeForbiddenSuffix = "#scope-forbidden"
	// noServerlessAccessFix says how to give a valid key without Serverless
	// access what it lacks. It replaces the authentication hint, since
	// checking the credentials would not help.
	noServerlessAccessFix = "Give the API key Serverless access in the Runware dashboard, or use a key that has it."
	// noServerlessAccessHint is the whole line when no command line about the
	// failure already says the key lacks the access.
	noServerlessAccessHint = "This API key has no Serverless access. " + noServerlessAccessFix
)

// isScopeForbidden reports whether re is the Serverless API's refusal of a
// valid API key without Serverless access.
func isScopeForbidden(re *transport.RunwareError) bool {
	return strings.HasSuffix(re.ProblemType, scopeForbiddenSuffix)
}

// ResumableError is an error that carries what the user needs to resume the
// work it cut short, such as the id of a task that may have started. The CLI
// prints one even when an interrupt stopped the command, which otherwise
// exits with the interrupted status alone. Resumable only marks the error.
type ResumableError interface {
	error
	Resumable()
}

// ExplainedError is an error whose message is the command's whole line about
// a failure, such as the file and step that failed. The text format prints the
// line before the auth hint, which otherwise replaces an API error's message
// on an auth error. Explained only marks the error.
type ExplainedError interface {
	error
	Explained()
}

// IsResumable reports whether err, or an error it wraps, is a ResumableError.
func IsResumable(err error) bool {
	_, ok := errors.AsType[ResumableError](err)
	return ok
}

// PrintError logs err with formatting that matches the CLI output format.
//
// Special cases:
//   - transport.ErrNoAPIKey → friendly "no key" message with auth hint
//   - *transport.RunwareError CodeAuth → "Authentication failed" with auth hint,
//     after the line of an ExplainedError; for a valid key without Serverless
//     access, a line saying so instead
//   - *transport.RunwareError other → full API error fields (JSON/YAML) or
//     structured key-value fields (table)
//   - *transport.ConnectionLostError → code responseLost with the task's
//     taskUUID and taskType, and its deliveryMethod when the request set one:
//     "runware result" can read the task when it is async
//
// For all other errors, err.Error() is used as the message.
func PrintError(logger *log.Logger, format output.Format, err error) {
	PrintErrorTo(logger, os.Stderr, format, err)
}

// PrintErrorTo logs err with formatting that matches the CLI output format,
// writing structured output to w.
func PrintErrorTo(logger *log.Logger, w io.Writer, format output.Format, err error) {
	if errors.Is(err, transport.ErrNoAPIKey) {
		if isStructuredFormat(format) {
			writeStructuredError(w, format, structuredErrors(map[string]any{
				"code":       "missingApiKey",
				fieldMessage: "No API key configured",
				"hint":       "Run 'runware auth login' to set your API key",
			}))
			return
		}
		logger.Error("No API key configured. Run 'runware auth login' to set your API key.")
		return
	}

	if lost, ok := errors.AsType[*transport.ConnectionLostError](err); ok {
		fields := map[string]any{
			"code":       transport.ResponseLostCode,
			fieldMessage: err.Error(),
			"taskType":   lost.TaskType,
			"taskUUID":   lost.TaskUUID,
		}
		if lost.DeliveryMethod != "" {
			fields["deliveryMethod"] = lost.DeliveryMethod
		}
		if isStructuredFormat(format) {
			writeStructuredError(w, format, structuredErrors(fields))
			return
		}
		logger.Error(err.Error(), fieldLogArgs(fields)...)
		return
	}

	if re, ok := errors.AsType[*transport.RunwareError](err); ok {
		if isStructuredFormat(format) {
			writeStructuredError(w, format, structuredErrors(re.APIFields()))
			return
		}

		switch {
		case re.Code == transport.CodeAuth && isScopeForbidden(re):
			hint := noServerlessAccessHint
			if e, ok := errors.AsType[ExplainedError](err); ok {
				// The command's line carries the API's reason, so only the fix follows it.
				hint = e.Error() + ". " + noServerlessAccessFix
			}
			logRunwareError(logger, re, hint)
		case re.Code == transport.CodeAuth:
			hint := "Authentication failed. Run 'runware auth status' to check the API key and what it may access."
			if e, ok := errors.AsType[ExplainedError](err); ok {
				hint = e.Error() + ". " + hint
			}
			logRunwareError(logger, re, hint)
		default:
			logRunwareError(logger, re, re.Message)
		}
		return
	}

	if isStructuredFormat(format) {
		writeStructuredError(w, format, structuredErrors(map[string]any{
			fieldMessage: err.Error(),
		}))
		return
	}
	logger.Error(err.Error())
}

// PrintErrorMsg logs a custom message, appending structured API error fields
// when err is a *transport.RunwareError. Use for warning-style output that does
// not exit the process.
func PrintErrorMsg(logger *log.Logger, format output.Format, message string, err error) {
	PrintErrorMsgTo(logger, os.Stderr, format, message, err)
}

// PrintErrorMsgTo logs a custom message and writes structured output to w.
func PrintErrorMsgTo(logger *log.Logger, w io.Writer, format output.Format, message string, err error) {
	if re, ok := errors.AsType[*transport.RunwareError](err); ok {
		if isStructuredFormat(format) {
			writeStructuredError(w, format, map[string]any{
				fieldMessage: message,
				"errors":     []map[string]any{re.APIFields()},
			})
			return
		}
		logRunwareError(logger, re, message)
		return
	}
	logger.Error(message)
}

func isStructuredFormat(format output.Format) bool {
	return format == output.FormatJSON || format == output.FormatYAML
}

func structuredErrors(item map[string]any) map[string]any {
	return map[string]any{"errors": []map[string]any{item}}
}

func logRunwareError(logger *log.Logger, re *transport.RunwareError, message string) {
	args := runwareErrorLogArgs(re)
	if len(args) == 0 {
		logger.Error(message)
		return
	}
	logger.Error(message, args...)
}

func runwareErrorLogArgs(re *transport.RunwareError) []any {
	return fieldLogArgs(re.APIFields())
}

// fieldLogArgs returns fields as key-value log arguments in key order, without
// the message, which the log line carries.
func fieldLogArgs(fields map[string]any) []any {
	keys := sortedFieldKeys(fields)
	args := make([]any, 0, len(keys)*2)
	for _, key := range keys {
		args = append(args, key, fields[key])
	}
	return args
}

func sortedFieldKeys(fields map[string]any) []string {
	keys := make([]string, 0, len(fields))
	for k := range fields {
		if k == fieldMessage || k == fieldProblemType {
			continue
		}
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func writeStructuredError(w io.Writer, format output.Format, data any) {
	switch format {
	case output.FormatJSON:
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(data) //nolint:errcheck,gosec
	case output.FormatYAML:
		enc := yaml.NewEncoder(w)
		enc.SetIndent(2)
		_ = enc.Encode(data) //nolint:errcheck,gosec
		_ = enc.Close()      //nolint:errcheck,gosec
	}
}
