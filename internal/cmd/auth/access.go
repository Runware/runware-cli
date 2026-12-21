package auth

import (
	"context"
	"errors"
	"log/slog"

	"github.com/runware/runware-cli/internal/api"
	serverlessapi "github.com/runware/runware-cli/internal/api/serverless"
	"github.com/runware/runware-cli/internal/api/transport"
	"github.com/runware/runware-cli/internal/config"
)

// Access an API key can have, as auth status names it.
const (
	accessInference  = "inference"
	accessServerless = "serverless"
)

// keyCheck is what each API said about an API key: nil where it accepted the key.
type keyCheck struct {
	inference  error
	serverless error
}

// access lists what the key may use, in a fixed order, or nothing when the
// Serverless API failed without a verdict, which would understate it.
func (c keyCheck) access() []string {
	if c.serverless != nil && !transport.IsAuthError(c.serverless) {
		return nil
	}
	var out []string
	if c.inference == nil {
		out = append(out, accessInference)
	}
	if c.serverless == nil {
		out = append(out, accessServerless)
	}
	return out
}

// err is nil when either API accepted the key. Otherwise it is the inference
// error, unless that one is a refusal and the Serverless API failed for
// another reason, which then says more about the key than the refusal does.
func (c keyCheck) err() error {
	if c.inference == nil || c.serverless == nil {
		return nil
	}
	if transport.IsAuthError(c.inference) && !transport.IsAuthError(c.serverless) {
		return c.serverless
	}
	return c.inference
}

// checkServerless asks the Serverless API for the organization's regions, a
// read-only call that every key with Serverless access may make.
func checkServerless(ctx context.Context, key string, logger *slog.Logger) error {
	_, err := serverlessapi.NewClient(key, config.GetServerlessBaseURL(), logger).ListRegions(ctx)
	return err
}

// errServerlessNotAsked stands for the Serverless API's answer when the
// inference API failed without a verdict on the key, so no answer may accept it.
var errServerlessNotAsked = errors.New("the Serverless API was not asked")

// checkKey asks the inference API first, through ping. The Serverless API is
// asked after a refusal, to accept a key with Serverless access alone, and
// after an acceptance, to report the key's access. A failure without a verdict
// (a server error, an unreachable API) is reported as it is, never settled by
// the Serverless API.
func checkKey(ctx context.Context, key string, ping func(context.Context) error, logger *slog.Logger) keyCheck {
	c := keyCheck{
		inference: ping(ctx),
	}
	if c.inference != nil && !transport.IsAuthError(c.inference) {
		c.serverless = errServerlessNotAsked
		return c
	}
	c.serverless = checkServerless(ctx, key, logger)
	return c
}

// pingInference checks the key against the inference API over HTTP.
func pingInference(key string, logger *slog.Logger) func(context.Context) error {
	return func(ctx context.Context) error {
		t, err := transport.DialHTTP(ctx, key, config.GetBaseURL(), logger)
		if err != nil {
			return err
		}
		defer t.Close() //nolint:errcheck
		_, err = api.NewClient(t, logger).Ping(ctx)
		return err
	}
}
