package serverless

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/runware/runware-cli/internal/api/serverless/gen"
	"github.com/runware/runware-cli/internal/api/transport"
)

// environmentPausedType is the problem type of a request refused because the
// environment's budget paused it. The pause holds until the budget is raised
// or the UTC month turns, so the refusal is not retryable.
const environmentPausedType = "https://docs.runware.ai/serverless/errors#environment-paused"

// problemUnprocessableEntity is the problem type of the API's 422 for a field
// that breaks a rule.
const problemUnprocessableEntity = "https://docs.runware.ai/serverless/errors#unprocessable-entity"

// FieldRefusal is the 422 the API answers when the field at pointer breaks a
// rule, for a request the CLI refuses before sending it. It carries the API's
// status and problem type, and the pointer as its parameter, so JSON and YAML
// output keep the fields the API's own refusal has.
func FieldRefusal(pointer, message string) *transport.RunwareError {
	re := transport.CreateRunwareError(
		rawCodeForStatus(http.StatusUnprocessableEntity),
		message,
		transport.RunwareErrorDetails{
			Parameter:  pointer,
			StatusCode: http.StatusUnprocessableEntity,
		},
	)
	re.ProblemType = problemUnprocessableEntity
	return re
}

// problemToError converts an RFC 9457 ProblemDetails (or a bare status) into a
// *transport.RunwareError so the CLI's shared error rendering (including the
// auth hint on 401/403) applies uniformly. Field-level 422 entries in `errors`
// are appended so validation failures are readable.
func problemToError(p *gen.ProblemDetails, statusCode int) error {
	// A proxy status such as Cloudflare's 520 has no standard text.
	msg := fmt.Sprintf("HTTP %d", statusCode)
	if text := http.StatusText(statusCode); text != "" {
		msg += ": " + text
	}
	var problemType string
	if p != nil {
		if p.Status != 0 {
			statusCode = int(p.Status)
		}
		switch {
		case p.Detail != nil && *p.Detail != "":
			msg = *p.Detail
		case p.Title != "":
			msg = p.Title
		}
		// The limit belongs to the headline: it is the organization's, not
		// one of the fields the errors lines point at.
		if limit := formatVolumeLimit(p); limit != "" {
			msg = msg + ": " + limit
		}
		if extra := formatProblemErrors(p.Errors); extra != "" {
			msg = msg + "\n" + extra
		}
		if shortfall := formatShortfall(p.Shortfall); shortfall != "" {
			msg = msg + "\n  shortfall: " + shortfall
		}
		if p.Type != "about:blank" {
			problemType = p.Type
		}
	}
	rawCode := rawCodeForStatus(statusCode)
	if problemType == environmentPausedType {
		rawCode = "environmentPaused"
	}
	re := transport.CreateRunwareError(
		rawCode,
		msg,
		transport.RunwareErrorDetails{StatusCode: statusCode},
	)
	re.ProblemType = problemType
	return re
}

func formatProblemErrors(errors *[]gen.ProblemError) string {
	if errors == nil || len(*errors) == 0 {
		return ""
	}
	lines := make([]string, 0, len(*errors))
	for _, e := range *errors {
		line := e.Detail
		if e.Pointer != nil && *e.Pointer != "" {
			line = *e.Pointer + ": " + e.Detail
		}
		if line == "" {
			continue
		}
		lines = append(lines, "  "+line)
	}
	return strings.Join(lines, "\n")
}

// formatVolumeLimit names the Shared Volume limit a volume-limit-exceeded
// conflict reports, with its cap and the requested value, or "" when the
// problem names none.
func formatVolumeLimit(p *gen.ProblemDetails) string {
	if p.Limit == nil || *p.Limit == "" {
		return ""
	}
	out := "limit " + *p.Limit
	if p.Cap != nil {
		out += fmt.Sprintf(", cap %d", *p.Cap)
	}
	if p.Current != nil {
		out += fmt.Sprintf(", current %d", *p.Current)
	}
	if p.Requested != nil {
		label := "requested"
		if p.RequestedIsIncrement != nil && *p.RequestedIsIncrement {
			label = "requested increase"
		}
		out += fmt.Sprintf(", %s %d", label, *p.Requested)
	}
	return out
}

func formatShortfall(amount *gen.MoneyAmount) string {
	if amount == nil || amount.Amount == "" {
		return ""
	}
	if amount.Currency == "" {
		return amount.Amount
	}
	return amount.Amount + " " + string(amount.Currency)
}

// problemFromBody attempts to decode an RFC 9457 ProblemDetails from a response
// body when the generated client did not bind a typed problem for this status.
// Falls back to a status-only error when the body is empty or not a problem.
func problemFromBody(body []byte, statusCode int) error {
	if len(body) > 0 {
		var p gen.ProblemDetails
		if err := json.Unmarshal(body, &p); err == nil && isProblemDetails(p) {
			return problemToError(&p, statusCode)
		}
	}
	return problemToError(nil, statusCode)
}

func isProblemDetails(p gen.ProblemDetails) bool {
	return p.Title != "" || p.Type != "" || p.Status != 0 || (p.Detail != nil && *p.Detail != "") || (p.Errors != nil && len(*p.Errors) > 0) || (p.Shortfall != nil && p.Shortfall.Amount != "")
}

// rawCodeForStatus maps an HTTP status to a raw error code string that
// transport.DeriveCode categorises correctly (notably 401/403 -> auth).
func rawCodeForStatus(statusCode int) string {
	switch statusCode {
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "resourceNotFound"
	case http.StatusConflict, http.StatusPreconditionFailed:
		return "conflict"
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return "validationFailed"
	case http.StatusPaymentRequired:
		return "paymentRequired"
	case http.StatusTooManyRequests:
		return "rateLimitExceeded"
	default:
		// Must be a key in transport.serverErrorCodes so DeriveCode returns
		// CodeServerError rather than CodeUnknown.
		return "internalServerError"
	}
}
