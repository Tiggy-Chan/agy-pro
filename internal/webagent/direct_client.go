package webagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	directUploadEndpoint = "https://push.clients6.google.com/upload/"
	maxDirectFileBytes   = 50 << 20 // 50 MiB per attachment
)

// webEngineMode controls transport selection via AGY_PRO_WEB_ENGINE:
//   - "auto" (default): fast HTTP direct transport where eligible, seamless fallback to CDP
//   - "direct": force direct HTTP transport for eligible calls
//   - "cdp": force browser CDP automation for all calls
func webEngineMode() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("AGY_PRO_WEB_ENGINE"))) {
	case "cdp", "browser":
		return "cdp"
	case "direct", "http", "fast":
		return "direct"
	default:
		return "auto"
	}
}

// isDirectTransportEligible reports whether a NativeRequest can run over the fast HTTP transport.
// Multi-step UI tools (Deep Research, Task Mode, Workspace @-extensions, custom Gems, media gen)
// remain on the hardened CDP browser engine where interactive controls and downloads live.
func isDirectTransportEligible(tool NativeTool, req NativeRequest, chatURL string, hasStoredConv bool) bool {
	if strings.TrimSpace(req.CDPURL) != "" {
		return false
	}
	if tool != NativeToolNone {
		return false
	}
	if strings.TrimSpace(req.Gem) != "" || len(req.Extensions) > 0 {
		return false
	}
	if strings.TrimSpace(req.OutputPath) != "" {
		return false
	}
	if strings.TrimSpace(chatURL) != "" && !hasStoredConv {
		return false
	}
	return true
}

// directConvContext identifies an existing server-side Gemini conversation turn for direct continuation.
type directConvContext struct {
	ConvID   string
	RespID   string
	ChoiceID string
}

// directAttachmentRef holds an uploaded attachment reference path and filename.
type directAttachmentRef struct {
	RefPath  string
	FileName string
}

// directStreamReply captures the parsed outcome of a direct StreamGenerate invocation.
type directStreamReply struct {
	Text            string
	ConvID          string
	RespID          string
	ChoiceID        string
	Sources         []string
	ServedModelID   string
	ServedModelName string
	ServerFailed    bool
	RateLimited     bool
	LimitNotice     string
	Downgraded      bool
	DowngradeReason string
}

// isLowTierModelName reports whether a model display label identifies a low-tier fast/flash model.
func isLowTierModelName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" {
		return false
	}
	for _, kw := range []string{"hydrogen", "flash", "fast", "lite", "mini", "快速", "日常帮助"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// isHighTierModelName reports whether a model display label identifies a flagship smart model.
func isHighTierModelName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" || isLowTierModelName(low) {
		return false
	}
	for _, kw := range []string{"carbon", "neon", "pro", "ultra", "deep think", "thinking", "advanced", "更深入", "代码和复杂"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// resolveDirectModelHeader selects the x-goog-ext-525001261-jspb header value for a direct call.
// Unless the caller explicitly requests "fast", agy-pro ALWAYS locks onto the account's smartest
// unlocked model (e.g. 4 Neon / 4 Carbon) instead of letting Google default to 4 Hydrogen.
func resolveDirectModelHeader(meta *directSessionMeta, requestedModel string) (modelID string, headerVal string, wantSmart bool) {
	norm := normalizeModelAlias(requestedModel)
	if norm == "fast" {
		id := fallbackFastModelID
		if meta != nil && len(meta.FastModelIDs) > 0 {
			id = meta.FastModelIDs[0]
		}
		return id, fmt.Sprintf(`[1,null,null,null,%q,null,null,0,[4],null,null,2]`, id), false
	}
	id := fallbackSmartModelID
	if meta != nil && strings.TrimSpace(meta.SmartModelID) != "" {
		id = strings.TrimSpace(meta.SmartModelID)
	}
	return id, fmt.Sprintf(`[1,null,null,null,%q,null,null,0,[4],null,null,2]`, id), true
}

// detectDirectModelDowngrade checks whether Gemini Web silently served a lower-tier model
// when a flagship smart model was required.
func detectDirectModelDowngrade(reqModelID string, fastModelIDs []string, reply *directStreamReply) (bool, string) {
	if reply == nil {
		return false, ""
	}
	servedID := strings.ToLower(strings.TrimSpace(reply.ServedModelID))
	servedName := strings.TrimSpace(reply.ServedModelName)

	if servedID != "" {
		for _, fid := range fastModelIDs {
			if servedID == strings.ToLower(strings.TrimSpace(fid)) {
				return true, fmt.Sprintf("server silently downgraded to low-tier model id=%s (%s)", servedID, servedName)
			}
		}
		if servedID == fallbackFastModelID {
			return true, fmt.Sprintf("server silently downgraded to low-tier model id=%s (%s)", servedID, servedName)
		}
	}
	if isLowTierModelName(servedName) {
		return true, fmt.Sprintf("server silently downgraded to low-tier model %q (id=%s)", servedName, servedID)
	}
	if reqModelID != "" && servedID != "" && !strings.EqualFold(servedID, reqModelID) && !isHighTierModelName(servedName) {
		return true, fmt.Sprintf("server returned unexpected non-flagship model id=%s (%q) instead of %s", servedID, servedName, reqModelID)
	}
	if IsDowngradeBanner(reply.LimitNotice) || (len(reply.Text) < 260 && IsDowngradeBanner(reply.Text)) {
		return true, fmt.Sprintf("server reported congestion/model-fallback notice: %s", strings.TrimSpace(reply.LimitNotice))
	}
	return false, ""
}

// uploadFileDirect uploads a local file via Google's two-step resumable upload endpoint
// and returns the temporary server reference path accepted by StreamGenerate.
func uploadFileDirect(ctx context.Context, client *http.Client, bundle *WebCookieBundle, meta *directSessionMeta, filePath string) (*directAttachmentRef, error) {
	if client == nil {
		client = directHTTP
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("read attachment %q: %w", filepath.Base(filePath), err)
	}
	if len(data) > maxDirectFileBytes {
		return nil, fmt.Errorf("attachment %q exceeds %d MiB direct upload limit", filepath.Base(filePath), maxDirectFileBytes>>20)
	}

	name := strings.NewReplacer("\r", "", "\n", "").Replace(filepath.Base(filePath))
	if name == "" {
		name = "attachment.bin"
	}
	contentType := detectUploadMIME(filePath, data)

	startURL := directUploadEndpoint
	if meta.AuthUser > 0 {
		startURL += "?authuser=" + strconv.Itoa(meta.AuthUser)
	}

	startReq, err := http.NewRequestWithContext(ctx, http.MethodPost, startURL, strings.NewReader("File name: "+name))
	if err != nil {
		return nil, err
	}
	applyStandardGeminiHeaders(startReq, bundle, "https://gemini.google.com", meta.AuthUser)
	startReq.Header.Set("Content-Type", "application/x-www-form-urlencoded;charset=UTF-8")
	startReq.Header.Set("X-Tenant-Id", "bard-storage")
	startReq.Header.Set("X-Goog-Upload-Protocol", "resumable")
	startReq.Header.Set("X-Goog-Upload-Command", "start")
	startReq.Header.Set("X-Goog-Upload-Header-Content-Length", strconv.Itoa(len(data)))
	startReq.Header.Set("X-Goog-Upload-Header-Content-Type", contentType)
	if meta.PushID != "" {
		startReq.Header.Set("Push-ID", meta.PushID)
	} else {
		startReq.Header.Set("Push-ID", "feeds/mcfe")
	}

	startResp, err := client.Do(startReq)
	if err != nil {
		return nil, fmt.Errorf("direct upload start: %w", err)
	}
	startBody, _ := io.ReadAll(io.LimitReader(startResp.Body, 4096))
	startResp.Body.Close()
	if startResp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("direct upload start HTTP %d: %s", startResp.StatusCode, strings.TrimSpace(string(startBody)))
	}
	uploadURL := strings.TrimSpace(startResp.Header.Get("X-Goog-Upload-URL"))
	if uploadURL == "" {
		return nil, errors.New("direct upload start response missing X-Goog-Upload-URL")
	}

	putReq, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	applyStandardGeminiHeaders(putReq, bundle, "https://gemini.google.com", meta.AuthUser)
	putReq.Header.Set("Content-Type", contentType)
	putReq.Header.Set("X-Tenant-Id", "bard-storage")
	putReq.Header.Set("X-Goog-Upload-Command", "upload, finalize")
	putReq.Header.Set("X-Goog-Upload-Offset", "0")
	if meta.PushID != "" {
		putReq.Header.Set("Push-ID", meta.PushID)
	} else {
		putReq.Header.Set("Push-ID", "feeds/mcfe")
	}

	putResp, err := client.Do(putReq)
	if err != nil {
		return nil, fmt.Errorf("direct upload finalize: %w", err)
	}
	refBytes, _ := io.ReadAll(io.LimitReader(putResp.Body, 4096))
	putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("direct upload finalize HTTP %d: %s", putResp.StatusCode, strings.TrimSpace(string(refBytes)))
	}
	ref := strings.TrimSpace(string(refBytes))
	if !strings.HasPrefix(ref, "/") {
		return nil, fmt.Errorf("direct upload returned invalid reference %q", ref)
	}
	return &directAttachmentRef{RefPath: ref, FileName: name}, nil
}

func detectUploadMIME(filePath string, sample []byte) string {
	if ext := strings.ToLower(filepath.Ext(filePath)); ext != "" {
		if m := mime.TypeByExtension(ext); m != "" {
			if semi := strings.IndexByte(m, ';'); semi > 0 {
				m = strings.TrimSpace(m[:semi])
			}
			return m
		}
		switch ext {
		case ".md", ".markdown", ".go", ".py", ".ts", ".tsx", ".js", ".jsx", ".rs", ".c", ".cc", ".cpp", ".h", ".hpp", ".sh", ".yaml", ".yml", ".toml", ".log", ".diff", ".patch", ".sql", ".env":
			return "text/plain"
		case ".webp":
			return "image/webp"
		case ".mp4":
			return "video/mp4"
		case ".mov":
			return "video/quicktime"
		case ".wav":
			return "audio/wav"
		case ".mp3":
			return "audio/mpeg"
		}
	}
	if len(sample) > 0 {
		detected := http.DetectContentType(sample)
		if semi := strings.IndexByte(detected, ';'); semi > 0 {
			detected = strings.TrimSpace(detected[:semi])
		}
		return detected
	}
	return "application/octet-stream"
}

// buildDirectStreamPayload encodes a StreamGenerate f.req form parameter for prompt, optional
// uploaded file references, and optional multi-turn conversation continuation tuple.
func buildDirectStreamPayload(prompt string, attachments []*directAttachmentRef, conv *directConvContext) (string, error) {
	var fileParts []any
	for _, att := range attachments {
		if att == nil || att.RefPath == "" {
			continue
		}
		fileParts = append(fileParts, []any{[]any{att.RefPath}, att.FileName})
	}
	var promptTuple []any
	if len(fileParts) > 0 {
		promptTuple = []any{prompt, 0, nil, fileParts}
	} else {
		promptTuple = []any{prompt}
	}

	convTuple := []any{"", "", ""}
	if conv != nil && conv.ConvID != "" {
		convTuple = []any{conv.ConvID, conv.RespID, conv.ChoiceID}
	}

	inner := []any{promptTuple, nil, convTuple}
	innerBytes, err := json.Marshal(inner)
	if err != nil {
		return "", err
	}
	outerBytes, err := json.Marshal([]any{nil, string(innerBytes)})
	if err != nil {
		return "", err
	}
	return string(outerBytes), nil
}

// runDirectOnce executes one prompt turn over pure Go HTTP against Gemini Web's StreamGenerate
// endpoint without launching or driving a browser tab.
func runDirectOnce(
	ctx context.Context,
	client *http.Client,
	bundle *WebCookieBundle,
	authUser int,
	prompt string,
	absFiles []string,
	conv *directConvContext,
	requestedModel string,
	allowDowngrade bool,
) (*directStreamReply, error) {
	if client == nil {
		client = directStreamHTTP
	}
	meta, err := fetchDirectBootstrap(ctx, directHTTP, bundle, authUser, false)
	if err != nil {
		return nil, err
	}

	var atts []*directAttachmentRef
	for _, f := range absFiles {
		ref, uErr := uploadFileDirect(ctx, client, bundle, meta, f)
		if uErr != nil {
			return nil, uErr
		}
		atts = append(atts, ref)
	}

	fReq, err := buildDirectStreamPayload(prompt, atts, conv)
	if err != nil {
		return nil, err
	}

	qVals := url.Values{}
	if meta.BuildID != "" {
		qVals.Set("bl", meta.BuildID)
	}
	if meta.SessionID != "" {
		qVals.Set("f.sid", meta.SessionID)
	}
	qVals.Set("hl", "en")
	qVals.Set("_reqid", strconv.Itoa(100000+rand.IntN(899999)))
	qVals.Set("rt", "c")

	endpoint := geminiBasePathForUser(authUser) + "/_/BardChatUi/data/assistant.lamda.BardFrontendService/StreamGenerate?" + qVals.Encode()
	form := url.Values{}
	form.Set("f.req", fReq)
	form.Set("at", meta.XSRFToken)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	applyStandardGeminiHeaders(req, bundle, "https://gemini.google.com", authUser)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded;charset=UTF-8")
	req.Header.Set("X-Same-Domain", "1")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Sec-Fetch-Mode", "cors")
	req.Header.Set("Sec-Fetch-Dest", "empty")
	reqModelID, modelHdrVal, wantSmart := resolveDirectModelHeader(meta, requestedModel)
	if modelHdrVal != "" {
		req.Header.Set("x-goog-ext-525001261-jspb", modelHdrVal)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("direct StreamGenerate request: %w", err)
	}
	defer resp.Body.Close()

	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("read direct StreamGenerate response: %w", err)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		invalidateDirectMeta(authUser)
		return nil, fmt.Errorf("direct StreamGenerate rejected (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return &directStreamReply{RateLimited: true, LimitNotice: "HTTP 429 rate-limited"}, fmt.Errorf("Gemini Web rate-limited (HTTP 429)")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("direct StreamGenerate HTTP %d", resp.StatusCode)
	}

	parsed := parseDirectStreamBody(string(rawBody))
	if parsed.RateLimited {
		return parsed, fmt.Errorf("Gemini Web rate-limited: %s", parsed.LimitNotice)
	}
	if parsed.ServerFailed {
		return parsed, fmt.Errorf("Gemini Web returned server failure frame (reply=%q)", parsed.Text)
	}
	if wantSmart && !allowDowngrade {
		if dg, reason := detectDirectModelDowngrade(reqModelID, meta.FastModelIDs, parsed); dg {
			parsed.Downgraded = true
			parsed.DowngradeReason = reason
			return parsed, fmt.Errorf("Gemini Web model downgrade rejected (%s)", reason)
		}
	}
	if looksLikeUpstreamFailureReply(parsed.Text) {
		parsed.ServerFailed = true
		return parsed, fmt.Errorf("Gemini Web returned fallback error reply: %q", parsed.Text)
	}
	if strings.TrimSpace(parsed.Text) == "" {
		return parsed, errors.New("direct StreamGenerate returned empty text response")
	}
	return parsed, nil
}

var reDirectCiteTag = regexp.MustCompile(`\[cite(?:_start|_end|:\s*[\d,\s]+)\]`)

// parseDirectStreamBody scans a chunked StreamGenerate response body and extracts the final
// candidate reply, conversation IDs, server failure flag, and any external citation links.
func parseDirectStreamBody(raw string) *directStreamReply {
	out := &directStreamReply{}
	cleaned := strings.TrimPrefix(raw, ")]}'")
	seenURLs := map[string]bool{}

	for _, line := range strings.Split(cleaned, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "[[") {
			continue
		}
		var outer []any
		if err := json.Unmarshal([]byte(line), &outer); err != nil {
			continue
		}
		for _, item := range outer {
			row, ok := item.([]any)
			if !ok || len(row) < 3 {
				continue
			}
			tag, _ := row[0].(string)
			if tag != "wrb.fr" {
				continue
			}
			// Check for explicit server error codes in row[5] when payload is null.
			if row[2] == nil && len(row) > 5 {
				if errStr := fmt.Sprint(row[5]); strings.Contains(errStr, "1050") || strings.Contains(errStr, "1037") {
					out.RateLimited = true
					out.LimitNotice = "usage limit reached (code " + errStr + ")"
				}
				continue
			}
			payloadStr, ok := row[2].(string)
			if !ok || strings.TrimSpace(payloadStr) == "" {
				continue
			}
			var inner []any
			if err := json.Unmarshal([]byte(payloadStr), &inner); err != nil {
				continue
			}

			// Protocol-level server error flag sits at slot 31 (bool true or non-zero number).
			if len(inner) > 31 && inner[31] != nil {
				switch fv := inner[31].(type) {
				case bool:
					if fv {
						out.ServerFailed = true
					}
				case float64:
					if fv != 0 {
						out.ServerFailed = true
					}
				}
			}

			// Conversation metadata tuple [cid, rid] at inner[1].
			if len(inner) > 1 {
				if meta, ok := inner[1].([]any); ok {
					if len(meta) > 0 {
						if cid, ok := meta[0].(string); ok && cid != "" {
							out.ConvID = cid
						}
					}
					if len(meta) > 1 {
						if rid, ok := meta[1].(string); ok && rid != "" {
							out.RespID = rid
						}
					}
				}
			}

			// Candidates array at inner[4]: each candidate has [rcid, [textParts...], ...].
			if len(inner) > 4 {
				if cands, ok := inner[4].([]any); ok && len(cands) > 0 {
					if first, ok := cands[0].([]any); ok {
						if len(first) > 0 {
							if rcid, ok := first[0].(string); ok && rcid != "" {
								out.ChoiceID = rcid
							}
						}
						if len(first) > 1 {
							if parts, ok := first[1].([]any); ok && len(parts) > 0 {
								if txt, ok := parts[0].(string); ok && strings.TrimSpace(txt) != "" {
									out.Text = txt
								}
							}
						}
					}
				}
			}

			// Protocol-level served model ID (slot 39) and display name (slot 42).
			if len(inner) > 39 {
				if mid, ok := inner[39].(string); ok && strings.TrimSpace(mid) != "" {
					out.ServedModelID = strings.TrimSpace(mid)
				}
			}
			if len(inner) > 42 {
				if mname, ok := inner[42].(string); ok && strings.TrimSpace(mname) != "" {
					out.ServedModelName = strings.TrimSpace(mname)
				}
			}

			collectDirectSourceURLs(inner, seenURLs, &out.Sources)
		}
	}

	if out.Text != "" {
		out.Text = strings.TrimSpace(stripInlineCiteMarkers(out.Text))
	}
	if b := ParseLimitBanner(out.Text); b != "" && len(out.Text) < 180 {
		out.RateLimited = true
		out.LimitNotice = b
	}
	return out
}

// stripInlineCiteMarkers removes Gemini Web's raw [cite: N] / [cite_start] tags outside fenced code blocks.
func stripInlineCiteMarkers(s string) string {
	if !strings.Contains(s, "[cite") {
		return s
	}
	lines := strings.Split(s, "\n")
	inFence := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			continue
		}
		if !inFence && strings.Contains(line, "[cite") {
			lines[i] = reDirectCiteTag.ReplaceAllString(line, "")
		}
	}
	return strings.Join(lines, "\n")
}

func collectDirectSourceURLs(v any, seen map[string]bool, out *[]string) {
	if len(*out) >= 20 {
		return
	}
	switch x := v.(type) {
	case string:
		if (strings.HasPrefix(x, "https://") || strings.HasPrefix(x, "http://")) &&
			!strings.Contains(x, "google.com/") && !strings.Contains(x, "gstatic.com/") &&
			!strings.Contains(x, "googleusercontent.com/") && !strings.Contains(x, "googleapis.com/") &&
			!seen[x] && len(x) < 300 {
			seen[x] = true
			*out = append(*out, x)
		}
	case []any:
		for _, item := range x {
			collectDirectSourceURLs(item, seen, out)
		}
	}
}

// directConvPageURL formats a clickable gemini.google.com/app/<id> URL from a server conv ID ("c_<hex>").
func directConvPageURL(convID string, authUser int) string {
	id := strings.TrimPrefix(strings.TrimSpace(convID), "c_")
	if id == "" {
		return ""
	}
	return geminiBasePathForUser(authUser) + "/app/" + id
}

// tryRunNativeDirect attempts the fast HTTP transport for eligible requests across up to maxAttempts
// accounts (with automatic failover on server failure/rate limit). Returns handled=false if callers
// should transparently fall back to the CDP browser engine.
func tryRunNativeDirect(
	ctx context.Context,
	store *Store,
	req NativeRequest,
	res *NativeResult,
	prompt string,
	absFiles []string,
	conv *directConvContext,
	maxAttempts int,
) (handled bool, err error) {
	bundle, cErr := EnsureSessionCookies(ctx, store, "", false)
	if cErr != nil || !bundle.HasAuthCookies() {
		return false, cErr
	}

	refreshedCookies := false
	for attempt := 0; attempt < maxAttempts; attempt++ {
		reply, dErr := runDirectOnce(ctx, directStreamHTTP, bundle, res.AuthUser, prompt, absFiles, conv, req.Model, req.AllowDowngrade)
		if dErr == nil && reply != nil {
			res.Reply = reply.Text
			res.Sources = reply.Sources
			res.DirectConvID = reply.ConvID
			res.DirectRespID = reply.RespID
			res.DirectChoiceID = reply.ChoiceID
			if reply.ServedModelName != "" {
				res.ServedModel = reply.ServedModelName
				if res.Model == "" {
					res.Model = reply.ServedModelName
				}
			}
			if u := directConvPageURL(reply.ConvID, res.AuthUser); u != "" {
				res.PageURL = u
			}
			if strings.TrimSpace(req.SaveTo) != "" && res.Reply != "" {
				if absOut, aErr := filepath.Abs(req.SaveTo); aErr == nil {
					if os.MkdirAll(filepath.Dir(absOut), 0o755) == nil {
						if os.WriteFile(absOut, []byte(res.Reply+"\n"), 0o644) == nil {
							res.SavedTo = absOut
						}
					}
				}
			}
			return true, nil
		}

		// If bootstrap/auth failed because cached cookies rotated, refresh cookie snapshot once via CDP.
		if !refreshedCookies && dErr != nil && (strings.Contains(dErr.Error(), "HTTP 401") || strings.Contains(dErr.Error(), "HTTP 403") || strings.Contains(dErr.Error(), "missing XSRF")) {
			refreshedCookies = true
			if fresh, fErr := EnsureSessionCookies(ctx, store, "", true); fErr == nil && fresh.HasAuthCookies() {
				bundle = fresh
				attempt-- // retry same account once with freshly captured cookies
				continue
			}
		}

		if reply != nil && reply.RateLimited && reply.LimitNotice != "" {
			res.QuotaNote = reply.LimitNotice
			recordPassiveWebLimit(store, reply.LimitNotice, res.Account, res.AuthUser)
		}
		if reply != nil && reply.Downgraded && reply.DowngradeReason != "" {
			res.QuotaNote = reply.DowngradeReason
		}

		retryable := reply != nil && (reply.RateLimited || reply.ServerFailed || reply.Downgraded)
		if !retryable || attempt+1 >= maxAttempts {
			// Never silently mask a confirmed low-tier model downgrade by falling back to CDP
			// on the same congested account; also skip slow CDP fallback if ctx has <25s left.
			if (reply != nil && reply.Downgraded) || webEngineMode() == "direct" || ctx.Err() != nil {
				return true, dErr
			}
			if dl, ok := ctx.Deadline(); ok && time.Until(dl) < 25*time.Second {
				return true, dErr
			}
			return false, dErr
		}

		// Fail over to the next ready account in the web pool.
		st2 := store.LoadState()
		fb := PickNextFallbackAccount(st2.Accounts, res.Account, res.AuthUser, nowUnix())
		if fb == nil {
			if (reply != nil && reply.Downgraded) || webEngineMode() == "direct" {
				return true, dErr
			}
			return false, dErr
		}
		prev := res.Account
		if prev == "" {
			prev = fmt.Sprintf("u:%d", res.AuthUser)
		}
		res.FailoverFrom = prev
		res.Account = fb.Account
		res.AuthUser = fb.AuthUser
		res.QuotaNote = fmt.Sprintf("Auto-failed over from %s -> %s", prev, fb.Account)
		res.Error = ""
		conv = nil // fresh chat on failover account
	}
	return false, errors.New("direct transport exhausted attempts")
}
