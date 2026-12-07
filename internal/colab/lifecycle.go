package colab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// AssignWithRetry allocates a runtime for email, automatically retrying once on 401/403
// with a forced OAuth token refresh.
func (c *Client) AssignWithRetry(
	ctx context.Context,
	email string,
	variant Variant,
	accelerator string,
	shape Shape,
	tokFn TokenProvider,
) (*Assignment, string, error) {
	return c.AssignWithRetryOpts(ctx, email, variant, accelerator, shape, tokFn, AssignOptions{})
}

// AssignWithRetryOpts allocates a runtime with custom AssignOptions and automatic 401/403 token refresh.
func (c *Client) AssignWithRetryOpts(
	ctx context.Context,
	email string,
	variant Variant,
	accelerator string,
	shape Shape,
	tokFn TokenProvider,
	opts AssignOptions,
) (*Assignment, string, error) {
	tok, err := tokFn(ctx, email, false)
	if err != nil {
		return nil, "", err
	}
	a, err := c.AssignWithOptions(ctx, tok, variant, accelerator, shape, opts)
	if err != nil && errors.Is(err, ErrUnauthorized) {
		tok, err = tokFn(ctx, email, true)
		if err != nil {
			return nil, "", err
		}
		a, err = c.AssignWithOptions(ctx, tok, variant, accelerator, shape, opts)
	}
	return a, tok, err
}

// AssignFallbackWithRetry walks a prioritized list of hardware candidates (e.g. G4 -> A100 -> L4),
// automatically falling back when a high-demand pool returns 502/503/504, 400, or times out.
// Stops immediately on HTTP 412 (too many active runtimes) or context cancellation.
func (c *Client) AssignFallbackWithRetry(
	ctx context.Context,
	email string,
	candidates []HardwareCandidate,
	tokFn TokenProvider,
	opts AssignOptions,
) (*Assignment, HardwareCandidate, error) {
	if len(candidates) == 0 {
		return nil, HardwareCandidate{}, errors.New("no hardware candidates specified")
	}
	var errs []string
	for idx, cand := range candidates {
		candOpts := opts
		if candOpts.MaxAttempts <= 0 {
			if len(candidates) > 1 {
				candOpts.MaxAttempts = 2
			} else {
				candOpts.MaxAttempts = 3
			}
		}
		if idx > 0 && opts.OnStatus != nil {
			opts.OnStatus(fmt.Sprintf("%s busy → fallback to %s ...", candidates[idx-1].Label(), cand.Label()))
		}
		a, _, err := c.AssignWithRetryOpts(ctx, email, cand.Variant, cand.Accelerator, cand.Shape, tokFn, candOpts)
		if err == nil {
			return a, cand, nil
		}
		if ctx.Err() != nil {
			return nil, cand, ctx.Err()
		}
		if errors.Is(err, ErrTooManyAssignments) || errors.Is(err, ErrUnauthorized) {
			return nil, cand, err
		}
		errs = append(errs, fmt.Sprintf("%s: %s", cand.Label(), shortAssignErr(err)))
		if idx == len(candidates)-1 {
			if len(candidates) == 1 {
				return nil, cand, err
			}
			return nil, cand, fmt.Errorf("all GPU/TPU candidates busy or failed (%s); last error: %w", strings.Join(errs, "; "), err)
		}
	}
	return nil, HardwareCandidate{}, errors.New("allocation failed")
}

// StopEndpoint terminates one VM endpoint on email, removes local session state, and re-probes CCU.
func (c *Client) StopEndpoint(
	ctx context.Context,
	email string,
	endpoint string,
	tokFn TokenProvider,
	store *Store,
) (*AccountStatus, error) {
	tok, err := tokFn(ctx, email, false)
	if err != nil {
		return nil, err
	}
	err = c.Unassign(ctx, tok, endpoint)
	if err != nil && errors.Is(err, ErrUnauthorized) {
		tok, err = tokFn(ctx, email, true)
		if err == nil {
			err = c.Unassign(ctx, tok, endpoint)
		}
	}
	// If backend says 404, the VM is already gone — still clean local state.
	var apiErr *APIError
	if err != nil && !(errors.As(err, &apiErr) && apiErr.StatusCode == 404) {
		return nil, err
	}
	if store != nil {
		_ = store.RemoveByEndpoint(endpoint)
	}
	after := c.ProbeAccount(ctx, email, tokFn, store)
	return after, nil
}

// StopAllForAccount stops every live Colab VM assigned to email and returns the verified post-stop CCU status.
func (c *Client) StopAllForAccount(
	ctx context.Context,
	email string,
	tokFn TokenProvider,
	store *Store,
) (int, *AccountStatus, error) {
	tok, err := tokFn(ctx, email, false)
	if err != nil {
		return 0, nil, err
	}
	assigns, err := c.ListAssignments(ctx, tok)
	if err != nil && errors.Is(err, ErrUnauthorized) {
		tok, err = tokFn(ctx, email, true)
		if err == nil {
			assigns, err = c.ListAssignments(ctx, tok)
		}
	}
	if err != nil {
		return 0, nil, err
	}

	stopped := 0
	var firstErr error
	for _, a := range assigns {
		if uErr := c.Unassign(ctx, tok, a.Endpoint); uErr != nil {
			var apiErr *APIError
			if !(errors.As(uErr, &apiErr) && apiErr.StatusCode == 404) {
				if firstErr == nil {
					firstErr = uErr
				}
				continue
			}
		}
		stopped++
		if store != nil {
			_ = store.RemoveByEndpoint(a.Endpoint)
		}
	}
	after := c.ProbeAccount(ctx, email, tokFn, store)
	return stopped, after, firstErr
}

// SyncAllAccounts refreshes sessions across the provided emails and returns all live SessionRecords.
func (c *Client) SyncAllAccounts(
	ctx context.Context,
	emails []string,
	tokFn TokenProvider,
	store *Store,
) ([]*SessionRecord, map[string]*AccountStatus) {
	statuses := c.ProbeAll(ctx, emails, tokFn, store, DefaultProbeMaxWorkers, nil)
	if store == nil {
		return nil, statuses
	}
	var all []*SessionRecord
	for _, e := range emails {
		all = append(all, store.ListSessionsSorted(e)...)
	}
	return all, statuses
}

// EnsureSessionFresh refreshes a session's runtime proxy token via /tun/m/assignments
// when it is missing or nearing expiry (within 2 minutes).
func (c *Client) EnsureSessionFresh(
	ctx context.Context,
	rec *SessionRecord,
	tokFn TokenProvider,
	store *Store,
) (*SessionRecord, error) {
	if rec == nil {
		return nil, errors.New("nil session")
	}
	if rec.Token != "" && rec.URL != "" && !rec.TokenExpiresAt.IsZero() && time.Until(rec.TokenExpiresAt) > 2*time.Minute {
		return rec, nil
	}
	tok, err := tokFn(ctx, rec.Email, false)
	if err != nil {
		return rec, err
	}
	assigns, err := c.ListAssignments(ctx, tok)
	if err != nil && errors.Is(err, ErrUnauthorized) {
		tok, err = tokFn(ctx, rec.Email, true)
		if err == nil {
			assigns, err = c.ListAssignments(ctx, tok)
		}
	}
	if err != nil {
		return rec, err
	}
	if store != nil {
		store.ReconcileAccount(rec.Email, assigns)
		if updated := store.GetSession(rec.Name); updated != nil {
			return updated, nil
		}
	}
	for _, a := range assigns {
		if a.Endpoint == rec.Endpoint {
			cp := *rec
			cp.Token = a.Proxy.Token
			cp.URL = a.Proxy.URL
			cp.TokenExpiresAt = a.Proxy.ExpiresAt
			return &cp, nil
		}
	}
	return nil, fmt.Errorf("Colab session %q (%s) is no longer active on server", rec.Name, rec.Endpoint)
}

// WrapScriptForRun wraps a local Python script so it executes inside /content with
// standard sys.argv, __file__, and __name__ == "__main__" semantics.
func WrapScriptForRun(scriptCode, scriptName string, args []string) string {
	argv := make([]string, 0, len(args)+1)
	if scriptName == "" {
		scriptName = "script.py"
	}
	argv = append(argv, scriptName)
	argv = append(argv, args...)
	argvJSON, _ := json.Marshal(argv)
	codeJSON, _ := json.Marshal(scriptCode)
	fileJSON, _ := json.Marshal("/content/" + scriptName)
	return fmt.Sprintf(
		"import os, sys, json\n"+
			"os.makedirs('/content', exist_ok=True)\n"+
			"os.chdir('/content')\n"+
			"sys.argv = json.loads(%q)\n"+
			"_code = json.loads(%q)\n"+
			"_ns = {'__name__': '__main__', '__file__': json.loads(%q)}\n"+
			"exec(compile(_code, _ns['__file__'], 'exec'), _ns)\n",
		string(argvJSON),
		string(codeJSON),
		string(fileJSON),
	)
}

// FormatEligibleGPUs joins unlocked GPUs concisely for compact CLI/TUI columns.
func FormatEligibleGPUs(ccu *CCUInfo) string {
	if ccu == nil || len(ccu.EligibleGPUs) == 0 {
		return "-"
	}
	return strings.Join(ccu.EligibleGPUs, ",")
}
