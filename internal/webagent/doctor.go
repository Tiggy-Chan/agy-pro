package webagent

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// DoctorCheck represents one diagnostic row in `agy-pro web doctor`.
type DoctorCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Warn   bool   `json:"warn,omitempty"`
	Detail string `json:"detail"`
	Hint   string `json:"hint,omitempty"`
}

// DoctorReport aggregates end-to-end health checks for Gemini Web gateway, tunnel, and CDP browser.
type DoctorReport struct {
	Workspace string        `json:"workspace"`
	CDPURL    string        `json:"cdp_url"`
	Checks    []DoctorCheck `json:"checks"`
}

// RunDoctor executes non-destructive environment & connectivity diagnostics.
func RunDoctor(ctx context.Context, store *Store, workspace, cdpURL string) *DoctorReport {
	return RunDoctorWithOptions(ctx, store, workspace, cdpURL, false)
}

// RunDoctorWithOptions executes environment diagnostics and, when live=true, runs an active
// read-only DOM contract probe against Gemini Web (login/editor, tools menu items, and /usage
// 5h+7d parser) inside a temporary ephemeral tab that is closed automatically on exit.
func RunDoctorWithOptions(ctx context.Context, store *Store, workspace, cdpURL string, live bool) *DoctorReport {
	if store == nil {
		store = NewStore("")
	}
	if strings.TrimSpace(cdpURL) == "" {
		cdpURL = store.LoadState().CDPURL
	}
	normCDP, err := NormalizeCDPBaseURL(cdpURL)
	if err != nil {
		normCDP = fmt.Sprintf("http://127.0.0.1:%d", DefaultCDPPort)
	}

	rep := &DoctorReport{
		Workspace: workspace,
		CDPURL:    normCDP,
	}

	// 1. Workspace check
	if ws, wErr := NewWorkspace(workspace); wErr == nil {
		rep.Workspace = ws.Root()
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "workspace",
			OK:     true,
			Detail: ws.Root(),
		})
	} else {
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "workspace",
			OK:     false,
			Detail: wErr.Error(),
		})
	}

	// 2. Ripgrep availability (optional, pure-Go fallback exists)
	if rg, rErr := exec.LookPath("rg"); rErr == nil {
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "ripgrep",
			OK:     true,
			Detail: rg,
		})
	} else {
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "ripgrep",
			OK:     true,
			Warn:   true,
			Detail: "not installed (using built-in pure-Go search fallback)",
			Hint:   "optional: install ripgrep for faster large-repo searches",
		})
	}

	// 3. cloudflared availability (optional — only needed for DevMode; auto-installable without Homebrew/Winget)
	if cf := FindCloudflaredForStore(store); cf != "" {
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "cloudflared",
			OK:     true,
			Detail: cf,
		})
	} else {
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "cloudflared",
			OK:     true,
			Warn:   true,
			Detail: "optional (not needed for default Tool-Bridge mode)",
			Hint:   "auto-install for DevMode via: agy-pro web setup-tunnel",
		})
	}

	// 4. Live Streamable HTTP Gateway
	if live, lErr := QueryLiveGatewayStatus(ctx, store); lErr == nil && live != nil && live.Gateway != nil {
		det := live.Gateway.LocalMCPURL
		if live.Gateway.PublicMCPURL != "" {
			det = live.Gateway.PublicMCPURL + " (root: " + live.Gateway.Workspace + ")"
		}
		if live.Gateway.Daemon {
			det = "[daemon] " + det
		}
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "gateway",
			OK:     true,
			Detail: det,
		})
	} else {
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "gateway",
			OK:     true,
			Warn:   true,
			Detail: "stopped (optional; Tool-Bridge works without gateway)",
			Hint:   "for DevMode background daemon: agy-pro web serve -d --root .",
		})
	}

	// 5. Chromium-family browser binary & saved isolated profile
	if br := FindBrowserBinary(); br != "" {
		profNote := "profile not signed in yet"
		if store.HasBrowserProfile() {
			profNote = "saved profile ready (auto-headless enabled)"
		}
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "browser",
			OK:     true,
			Detail: br + " (" + profNote + ")",
		})
	} else {
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "browser",
			OK:     false,
			Detail: "no Chrome/Chromium/Edge/Brave binary found",
			Hint:   "install Google Chrome/Edge or set AGY_PRO_CHROME=/path/to/chrome",
		})
	}

	// 6. Chrome CDP connectivity & Gemini tab presence
	pCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	ver, targets, cErr := DiscoverCDP(pCtx, normCDP)
	cancel()
	if cErr != nil {
		if store.HasBrowserProfile() {
			rep.Checks = append(rep.Checks, DoctorCheck{
				Name:   "cdp",
				OK:     true,
				Detail: fmt.Sprintf("standby (auto-launches silent headless Chrome on demand at %s)", normCDP),
			})
		} else {
			rep.Checks = append(rep.Checks, DoctorCheck{
				Name:   "cdp",
				OK:     false,
				Warn:   true,
				Detail: fmt.Sprintf("not signed in yet (%s)", normCDP),
				Hint:   "sign in once via: agy-pro web login (add extra Pro accounts with: agy-pro web login --add)",
			})
		}
	} else {
		geminiTabs := 0
		devModeTabs := 0
		for _, t := range targets {
			lu := strings.ToLower(t.URL)
			if strings.Contains(lu, "gemini.google.com") {
				geminiTabs++
				if strings.Contains(lu, "/devmode") {
					devModeTabs++
				}
			}
		}
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "cdp",
			OK:     true,
			Detail: fmt.Sprintf("%s (%d tab(s), %d gemini, %d devmode)", ver.Browser, len(targets), geminiTabs, devModeTabs),
		})
	}

	// 7. Cached Gemini Web multi-account pool quota
	st := store.LoadState()
	if len(st.Accounts) > 0 {
		sum := SummarizePool(st.Accounts, nowUnix())
		detail := fmt.Sprintf("%d account(s) (%d paid · %d ready · 5h Σ%.0f%% · 7d Σ%.0f%%)",
			sum.TotalAccounts, sum.PaidAccounts, sum.ReadyAccounts, sum.H5Sum, sum.D7Sum)
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "web_pool",
			OK:     sum.ReadyAccounts > 0,
			Warn:   sum.ReadyAccounts == 0,
			Detail: detail,
		})
	} else {
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "web_pool",
			OK:     true,
			Warn:   true,
			Detail: "no Gemini Web accounts probed yet",
			Hint:   "run `agy-pro web login` then `agy-pro web quota`",
		})
	}

	if live {
		rep.Checks = append(rep.Checks, probeLiveDOMContract(ctx, store, normCDP)...)
	}

	return rep
}

func probeLiveDOMContract(ctx context.Context, store *Store, cdpURL string) []DoctorCheck {
	probeCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()

	activeCDP, _, err := EnsureCDP(probeCtx, store, cdpURL)
	if err != nil {
		return []DoctorCheck{{
			Name:   "dom_live",
			OK:     false,
			Detail: err.Error(),
			Hint:   "sign in once via `agy-pro web login` before running `agy-pro web doctor --live`",
		}}
	}
	store.TouchBrowserActivity()
	defer store.TouchBrowserActivity()

	target, err := OpenCDPTarget(probeCtx, activeCDP, GeminiAppURLFor(0))
	if err != nil || target == nil || target.WebSocketDebuggerURL == "" {
		return []DoctorCheck{{
			Name:   "dom_live",
			OK:     false,
			Detail: fmt.Sprintf("open ephemeral probe tab failed: %v", err),
		}}
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer closeCancel()
		CloseCDPTarget(closeCtx, activeCDP, target.ID)
	}()

	sess, err := DialCDP(probeCtx, target.WebSocketDebuggerURL)
	if err != nil {
		return []DoctorCheck{{
			Name:   "dom_live",
			OK:     false,
			Detail: fmt.Sprintf("dial CDP probe tab: %v", err),
		}}
	}
	defer sess.Close()
	_, _ = sess.Call(probeCtx, "Page.enable", nil)

	var checks []DoctorCheck

	// 1. Login + prompt editor readiness
	ready, rErr := waitForGeminiReady(probeCtx, sess, 18*time.Second)
	if rErr != nil {
		checks = append(checks, DoctorCheck{
			Name:   "dom_editor",
			OK:     false,
			Detail: fmt.Sprintf("prompt editor not detected: %v", rErr),
			Hint:   "Gemini Web UI may have changed or network timed out",
		})
		return checks
	}
	if ready.NeedsHuman {
		checks = append(checks, DoctorCheck{
			Name:   "dom_editor",
			OK:     false,
			Warn:   true,
			Detail: ready.Reason,
			Hint:   "run `agy-pro web login` to refresh Google session",
		})
		return checks
	}
	checks = append(checks, DoctorCheck{
		Name:   "dom_editor",
		OK:     true,
		Detail: fmt.Sprintf("signed-in prompt editor ready (%s)", ready.URL),
	})

	// 1b. Segmented Chat / Task mode toggle check
	const jsProbeTaskToggle = `(async function() {
		for (let i = 0; i < 10; i++) {
			const btns = Array.from(document.querySelectorAll('button.gem-segmented-button-action, button[aria-pressed]')).filter(b => b.offsetParent !== null);
			const labels = btns.map(b => (b.innerText || '').trim()).filter(Boolean);
			const taskBtn = btns.find(b => {
				const t = (b.innerText || '').trim().toLowerCase();
				return t === '任务' || t === 'task' || t === 'tasks';
			});
			const chatBtn = btns.find(b => {
				const t = (b.innerText || '').trim().toLowerCase();
				return t === '对话' || t === 'chat';
			});
			if (taskBtn) {
				taskBtn.click();
				await new Promise(r => setTimeout(r, 300));
				const pressed = taskBtn.getAttribute('aria-pressed') === 'true';
				if (chatBtn) {
					chatBtn.click();
					await new Promise(r => setTimeout(r, 250));
				}
				return { found: true, pressed, labels };
			}
			await new Promise(r => setTimeout(r, 250));
		}
		return { found: false, pressed: false, labels: [] };
	})()`
	var taskToggle struct {
		Found   bool     `json:"found"`
		Pressed bool     `json:"pressed"`
		Labels  []string `json:"labels"`
	}
	if err := sess.EvalJSON(probeCtx, jsProbeTaskToggle, &taskToggle); err == nil && taskToggle.Found {
		checks = append(checks, DoctorCheck{
			Name:   "dom_task",
			OK:     taskToggle.Pressed,
			Warn:   !taskToggle.Pressed,
			Detail: fmt.Sprintf("chat/task toggle ready (%s)", strings.Join(taskToggle.Labels, " / ")),
		})
	} else {
		checks = append(checks, DoctorCheck{
			Name:   "dom_task",
			OK:     true,
			Warn:   true,
			Detail: "Task mode segmented toggle ('任务'/'Task') not shown on this account/UI",
		})
	}

	// 2. Non-destructive tools menu probe (top-level + More tools submenu, with brief hydration wait)
	const jsProbeTools = `(async function() {
		let openBtn = null;
		for (let i = 0; i < 12; i++) {
			const btns = Array.from(document.querySelectorAll('button'));
			openBtn = btns.find(b => {
				if (b.offsetParent === null) return false;
				const aria = (b.getAttribute('aria-label') || '').toLowerCase();
				const txt = (b.innerText || '').trim().toLowerCase();
				return aria.includes('上传和工具') || aria.includes('upload and tools') || aria === 'tools' || txt === 'tools' || txt === '工具';
			});
			if (openBtn) break;
			await new Promise(r => setTimeout(r, 300));
		}
		if (!openBtn) return { opened: false, items: [] };
		openBtn.click();
		await new Promise(r => setTimeout(r, 500));
		const collect = () => Array.from(document.querySelectorAll('.cdk-overlay-container gem-menu-item, .cdk-overlay-container [role="menuitem"], .cdk-overlay-container [role="menuitemcheckbox"], .cdk-overlay-container button'))
			.filter(el => el.offsetParent !== null)
			.map(el => ((el.innerText || '') + ' ' + (el.getAttribute('aria-label') || '')).trim().toLowerCase())
			.filter(Boolean);
		const seen = new Set(collect());
		const moreEl = Array.from(document.querySelectorAll('.cdk-overlay-container gem-menu-item, .cdk-overlay-container [role="menuitem"], .cdk-overlay-container button'))
			.find(el => {
				if (el.offsetParent === null) return false;
				const t = (el.innerText || '').trim().toLowerCase();
				return t.includes('更多工具') || t.includes('more tools');
			});
		if (moreEl) {
			moreEl.click();
			await new Promise(r => setTimeout(r, 450));
			for (const x of collect()) seen.add(x);
		}
		document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
		await new Promise(r => setTimeout(r, 120));
		document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
		return { opened: true, items: Array.from(seen) };
	})()`

	var toolProbe struct {
		Opened bool     `json:"opened"`
		Items  []string `json:"items"`
	}
	if err := sess.EvalJSON(probeCtx, jsProbeTools, &toolProbe); err != nil || !toolProbe.Opened {
		checks = append(checks, DoctorCheck{
			Name:   "dom_tools",
			OK:     false,
			Detail: "could not open Gemini Web tools menu ('上传和工具' / 'Tools')",
			Hint:   "Gemini Web toolbar aria-label/selector may have changed",
		})
	} else {
		type toolSpec struct {
			name   string
			labels []string
		}
		specs := []toolSpec{
			{"deep_research", []string{"deep research", "深度研究"}},
			{"canvas", []string{"canvas", "画布"}},
			{"image", []string{"制作图片", "生成图片", "create image", "generate image", "imagen"}},
			{"video", []string{"制作视频", "生成视频", "create video", "generate video", "veo"}},
			{"music", []string{"制作音乐", "生成音乐", "create music", "generate music", "lyria"}},
		}
		var found, missing []string
		for _, sp := range specs {
			hit := false
			for _, item := range toolProbe.Items {
				for _, w := range sp.labels {
					if strings.Contains(item, w) {
						hit = true
						break
					}
				}
				if hit {
					break
				}
			}
			if hit {
				found = append(found, sp.name)
			} else {
				missing = append(missing, sp.name)
			}
		}
		detail := fmt.Sprintf("found: %s", strings.Join(found, ", "))
		if len(missing) > 0 {
			detail += fmt.Sprintf(" (not shown: %s)", strings.Join(missing, ", "))
		}
		checks = append(checks, DoctorCheck{
			Name:   "dom_tools",
			OK:     len(found) >= 2,
			Warn:   len(found) >= 2 && len(missing) > 0,
			Detail: detail,
		})
	}

	// 3. Usage page 5h + 7d parser contract check (/u/0/usage)
	usageURL := GeminiUsageURLFor(0)
	if err := sess.Navigate(probeCtx, usageURL); err != nil {
		checks = append(checks, DoctorCheck{
			Name:   "dom_usage",
			OK:     false,
			Detail: fmt.Sprintf("navigate %s failed: %v", usageURL, err),
		})
		return checks
	}
	var parsed *WebQuota
	uDeadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(uDeadline) {
		var snap struct {
			URL  string        `json:"url"`
			Body string        `json:"body"`
			Bars []progressDOM `json:"bars"`
		}
		const jsReadUsage = `(function(){
			const bars = Array.from(document.querySelectorAll('[role="progressbar"], mat-progress-bar')).map(el => ({
				label: (el.getAttribute('aria-label') || (el.parentElement ? el.parentElement.innerText : '') || '').slice(0, 120),
				value_now: parseFloat(el.getAttribute('aria-valuenow') || 'NaN'),
				value_max: parseFloat(el.getAttribute('aria-valuemax') || '100'),
				has_value: el.hasAttribute('aria-valuenow')
			}));
			return { url: location.href || '', body: document.body ? document.body.innerText : '', bars };
		})()`
		if e := sess.EvalJSON(probeCtx, jsReadUsage, &snap); e == nil && looksLikeLoadedUsagePage(snap.Body, snap.Bars) {
			parsed = ParseUsagePageText(snap.Body, snap.URL, "", snap.Bars, nowUnix())
			break
		}
		time.Sleep(450 * time.Millisecond)
	}
	if parsed == nil {
		checks = append(checks, DoctorCheck{
			Name:   "dom_usage",
			OK:     false,
			Detail: "timed out waiting for /u/0/usage quota page to render",
		})
	} else {
		has5h := parsed.H5Rem != nil
		has7d := parsed.D7Rem != nil
		h5Str, d7Str := "missing", "missing"
		if has5h {
			h5Str = fmt.Sprintf("%.0f%%", *parsed.H5Rem)
		}
		if has7d {
			d7Str = fmt.Sprintf("%.0f%%", *parsed.D7Rem)
		}
		checks = append(checks, DoctorCheck{
			Name:   "dom_usage",
			OK:     has5h || has7d,
			Warn:   !(has5h && has7d),
			Detail: fmt.Sprintf("plan=%s · 5h_rem=%s · 7d_rem=%s", parsed.Plan, h5Str, d7Str),
			Hint: func() string {
				if !(has5h && has7d) {
					return "one quota window label did not match; inspect `agy-pro web status --json` raw_excerpt"
				}
				return ""
			}(),
		})
	}
	return checks
}
