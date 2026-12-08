package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/google/uuid"

	"github.com/Tiggy-Chan/agy-pro/internal/colab"
	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/runner"
	"github.com/Tiggy-Chan/agy-pro/internal/ui"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

func renderColabHelp() string {
	cmdLine := func(cmd, desc string) string {
		return "  " + ui.SHeadDim.Render(ui.Pad(cmd, 34, ui.AlignLeft)) + " " + desc + "\n"
	}
	var b strings.Builder
	b.WriteString("\n" + ui.Brand("agy-pro colab") + " " + ui.SDim.Render("— "+i18n.T("colab.help.tagline")) + "\n\n")
	b.WriteString(ui.SHead.Render(i18n.T("colab.help.commands")) + "\n")
	b.WriteString(cmdLine("agy-pro colab [status] [-r]", i18n.T("colab.help.cmd.status")))
	b.WriteString(cmdLine("agy-pro colab new [--gpu L4]", i18n.T("colab.help.cmd.new")))
	b.WriteString(cmdLine("agy-pro colab run [--gpu L4] a.py", i18n.T("colab.help.cmd.run")))
	b.WriteString(cmdLine("agy-pro colab exec [-s S] -f a.py", i18n.T("colab.help.cmd.exec")))
	b.WriteString(cmdLine("agy-pro colab ssh [-s S] [-- cmd]", i18n.T("colab.help.cmd.ssh")))
	b.WriteString(cmdLine("agy-pro colab stop [-s S|--all]", i18n.T("colab.help.cmd.stop")))
	b.WriteString(cmdLine("agy-pro colab sessions", i18n.T("colab.help.cmd.sessions")))
	b.WriteString(cmdLine("agy-pro colab ls [path]", i18n.T("colab.help.cmd.ls")))
	b.WriteString(cmdLine("agy-pro colab upload <loc> [rem]", i18n.T("colab.help.cmd.upload")))
	b.WriteString(cmdLine("agy-pro colab download <rem> [loc]", i18n.T("colab.help.cmd.download")))
	b.WriteString(cmdLine("agy-pro colab rm <remote_path>", i18n.T("colab.help.cmd.rm")))
	b.WriteString(cmdLine("agy-pro colab url [-s S]", i18n.T("colab.help.cmd.url")))
	b.WriteString(cmdLine("agy-pro colab billing --day <1-31>", i18n.T("colab.help.cmd.billing")))
	b.WriteString(cmdLine("agy-pro colab rates", i18n.T("colab.help.cmd.rates")))
	b.WriteString("\n" + ui.SDim.Render("  "+i18n.T("colab.help.footer")) + "\n")
	return b.String()
}

func cmdColab(v *vault.Vault, args []string) int {
	if len(args) == 0 {
		return cmdColabStatus(v, nil)
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "-h", "--help", "help":
		fmt.Print(renderColabHelp())
		return 0
	case "status", "usage", "st":
		return cmdColabStatus(v, rest)
	case "new", "create":
		return cmdColabNew(v, rest)
	case "sessions", "ps":
		return cmdColabSessions(v, rest)
	case "exec":
		return cmdColabExec(v, rest)
	case "run":
		return cmdColabRun(v, rest)
	case "ssh":
		return cmdColabSSH(v, rest)
	case "ls":
		return cmdColabLS(v, rest)
	case "upload", "up":
		return cmdColabUpload(v, rest)
	case "download", "dl":
		return cmdColabDownload(v, rest)
	case "rm", "del":
		return cmdColabRM(v, rest)
	case "stop", "kill":
		return cmdColabStop(v, rest)
	case "url":
		return cmdColabURL(v, rest)
	case "billing":
		return cmdColabBilling(v, rest)
	case "rates", "pricing":
		return cmdColabRates()
	case "watch":
		return cmdColabWatch(v, rest)
	default:
		if strings.HasPrefix(sub, "-") {
			return cmdColabStatus(v, args)
		}
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("colab.err.unknown_subcmd", sub))
		fmt.Fprint(os.Stderr, renderColabHelp())
		return 2
	}
}

func colabEnv(v *vault.Vault) (*colab.Client, *colab.Store, *colab.VaultTokenProvider, map[string]*vault.Account, []string, string) {
	accounts := v.ListAccounts()
	st := v.LoadState()
	order := v.OrderedEmails(accounts, st)
	active := st.Active
	if _, ok := accounts[active]; !ok && len(order) > 0 {
		active = order[0]
	}
	return colab.NewClient(), colab.NewStore(v.StateDir), colab.NewVaultTokenProvider(v, vault.FindAgyBinary()), accounts, order, active
}

func cmdColabStatus(v *vault.Vault, args []string) int {
	var acctNeedle string
	var asJSON, maskFlag, useCache bool
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Print(renderColabHelp())
			return 0
		case a == "-r" || a == "--refresh":
			useCache = false
		case a == "--cached":
			useCache = true
		case a == "--json":
			asJSON = true
		case a == "--mask":
			maskFlag = true
		case (a == "--account" || a == "-a") && i+1 < len(args):
			acctNeedle = args[i+1]
			i++
		case strings.HasPrefix(a, "--account="):
			acctNeedle = strings.TrimPrefix(a, "--account=")
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		}
	}
	masked := maskFlag || ui.MaskEnabled()
	client, store, tokProv, _, order, active := colabEnv(v)
	if len(order) == 0 {
		fmt.Println(ui.SAmber.Render("!") + " " + i18n.T("common.pool_empty_short", ui.SHeadDim.Render("agy-pro auth login"), ui.SHeadDim.Render("agy-pro auth import <dir>")))
		return 1
	}

	targets := order
	if acctNeedle != "" {
		matched, errMsg := matchEmail(order, acctNeedle)
		if matched == "" {
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), errMsg)
			return 2
		}
		targets = []string{matched}
	}

	ctx, stopSig := signal.NotifyContext(context.Background(), colab.CleanupSignals()...)
	defer stopSig()

	var statuses map[string]*colab.AccountStatus
	if useCache {
		ps := store.LoadState()
		statuses = ps.Snapshots
	} else {
		if !asJSON {
			ui.StderrProgress(i18n.T("colab.status.probing", len(targets)), false)
		}
		statuses = client.ProbeAll(ctx, targets, tokProv.Token, store, colab.DefaultProbeMaxWorkers, func(done, total int, email string, st *colab.AccountStatus) {
			if asJSON {
				return
			}
			tag := "ok"
			if st != nil && st.Error != "" {
				tag = "err"
			} else if st != nil && st.CCU != nil {
				tag = fmt.Sprintf("%.2f CU", st.CCU.CurrentBalance)
			}
			ui.StderrProgress(i18n.T("colab.status.probing_progress", done, total, ui.DisplayEmail(email, masked), tag), false)
		})
		if !asJSON {
			ui.StderrProgress("", true)
		}
	}

	if asJSON {
		out := make([]*colab.AccountStatus, 0, len(targets))
		for _, e := range targets {
			st := statuses[e]
			if st == nil {
				st = &colab.AccountStatus{Email: e}
			}
			cp := *st
			cp.Email = ui.DisplayEmail(e, masked)
			if len(st.Assignments) > 0 {
				cp.Assignments = make([]colab.Assignment, len(st.Assignments))
				for i, a := range st.Assignments {
					a.Proxy.Token = ""
					cp.Assignments[i] = a
				}
			}
			out = append(out, &cp)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
		return 0
	}

	renderColabStatusCard(targets, active, statuses, store, masked)
	return 0
}

func renderColabStatusCard(order []string, active string, statuses map[string]*colab.AccountStatus, store *colab.Store, masked bool) {
	termW := ui.TerminalColumns(88)
	cardW := termW
	if cardW > 112 {
		cardW = 112
	}
	if cardW < 64 {
		cardW = 64
	}
	innerW := cardW - 6

	totalCU := 0.0
	totalBurn := 0.0
	totalActive := 0
	paidAccounts := 0
	for _, e := range order {
		st := statuses[e]
		if st == nil || st.CCU == nil {
			continue
		}
		totalCU += st.CCU.CurrentBalance
		totalBurn += st.BurnRate()
		totalActive += st.ActiveCount()
		if st.CCU.CurrentBalance > 0.01 || st.CCU.HasPremiumGPU() {
			paidAccounts++
		}
	}

	leftHead := ui.Brand("agy-pro colab") + "  " +
		ui.SBold.Render(fmt.Sprintf("%.2f CU", totalCU)) +
		ui.SDim.Render(fmt.Sprintf(" · %d/%d pro", paidAccounts, len(order)))
	var rightHead string
	if totalActive > 0 || totalBurn > 0.001 {
		rightHead = ui.BadgeFull.Render(fmt.Sprintf("● %d LIVE · %.2f CU/h", totalActive, totalBurn))
	} else {
		rightHead = ui.SGoodB.Render(i18n.T("colab.status.idle_zero_burn"))
	}
	headLine := leftHead
	if gap := innerW - lipgloss.Width(headLine) - lipgloss.Width(rightHead); gap > 1 {
		headLine += strings.Repeat(" ", gap) + rightHead
	} else {
		headLine += "  " + rightHead
	}

	var body strings.Builder
	body.WriteString(headLine + "\n")
	body.WriteString(ui.Hairline(innerW) + "\n")

	if totalActive > 0 || totalBurn > 0.001 {
		body.WriteString(ui.SAmberB.Render("  ! "+i18n.T("colab.status.burn_alert", totalActive, totalBurn)) + "\n")
		body.WriteString(ui.Hairline(innerW) + "\n")
	}

	compact := innerW < 88
	rows := make([][]string, 0, len(order))
	for _, e := range order {
		st := statuses[e]
		dot := ui.SDim.Render("○")
		if e == active {
			dot = ui.SGoodB.Render("●")
		}
		emDisp := ui.DisplayEmail(e, masked)
		emCell := emDisp
		if e == active {
			emCell = ui.SBold.Render(emDisp)
		}

		var cuCell, burnCell, vmCell, gpuCell, expCell string
		if st == nil {
			cuCell = ui.SDim.Render("-")
			burnCell = ui.SDim.Render("-")
			vmCell = ui.SDim.Render("-")
			gpuCell = ui.SDim.Render("-")
			expCell = ui.SDim.Render("-")
		} else if st.Error != "" && st.CCU == nil {
			cuCell = ui.SAmber.Render("! err")
			burnCell = ui.SDim.Render("-")
			vmCell = ui.SDim.Render("-")
			gpuCell = ui.SDim.Render(ui.Truncate(st.Error, 22))
			expCell = ui.SDim.Render("-")
		} else if st.CCU != nil {
			if st.CCU.CurrentBalance >= 10 {
				cuCell = ui.SGoodB.Render(fmt.Sprintf("%.2f", st.CCU.CurrentBalance))
			} else if st.CCU.CurrentBalance > 0.01 {
				cuCell = ui.SAmberB.Render(fmt.Sprintf("%.2f", st.CCU.CurrentBalance))
			} else {
				cuCell = ui.SDim.Render("0.00")
			}
			if st.BurnRate() > 0.001 {
				burnCell = ui.SRedB.Render(fmt.Sprintf("%.2f/h", st.BurnRate()))
			} else {
				burnCell = ui.SDim.Render("0.00/h")
			}
			if st.ActiveCount() > 0 {
				vmCell = ui.SAmberB.Render(fmt.Sprintf("● %d", st.ActiveCount()))
			} else {
				vmCell = ui.SDim.Render("0")
			}
			gpus := colab.FormatEligibleGPUs(st.CCU)
			if st.CCU.HasPremiumGPU() {
				gpuCell = ui.SHeadDim.Render(gpus)
			} else {
				gpuCell = ui.SDim.Render(gpus)
			}
			if st.Expiry != nil {
				expStr := fmt.Sprintf("%.1f CU / %dd", st.Expiry.Units, st.Expiry.DaysUntilExpiry)
				if st.Expiry.DaysUntilExpiry <= 14 {
					expCell = ui.SAmber.Render(expStr)
				} else {
					expCell = ui.SDim.Render(expStr)
				}
			} else {
				expCell = ui.SDim.Render("-")
			}
		}

		if compact {
			rows = append(rows, []string{dot, emCell, cuCell, burnCell, vmCell, gpuCell})
		} else {
			rows = append(rows, []string{dot, emCell, cuCell, burnCell, vmCell, gpuCell, expCell})
		}
	}

	if compact {
		body.WriteString(ui.RenderTable(
			[]string{"", "ACCOUNT", "CU", "BURN", "VM", "GPUS"},
			rows,
			[]ui.Align{ui.AlignLeft, ui.AlignLeft, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignLeft},
			innerW, 1,
		))
	} else {
		body.WriteString(ui.RenderTable(
			[]string{"", "ACCOUNT", "CU", "BURN", "VM", "ELIGIBLE GPUS", "90D EXPIRY"},
			rows,
			[]ui.Align{ui.AlignLeft, ui.AlignLeft, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignLeft, ui.AlignRight},
			innerW, 1,
		))
	}

	// Show active sessions section if any
	activeSess := store.ListSessionsSorted("")
	if len(activeSess) > 0 {
		body.WriteString("\n" + ui.Hairline(innerW) + "\n")
		body.WriteString(ui.SHead.Render("  "+i18n.T("colab.status.active_sessions", len(activeSess))) + "\n")
		epMaxW := innerW - 44
		if epMaxW < 18 {
			epMaxW = 18
		}
		sRows := make([][]string, 0, len(activeSess))
		for _, s := range activeSess {
			sRows = append(sRows, []string{
				ui.SAccentB.Render(s.Name),
				ui.SBold.Render(s.Accelerator),
				ui.SDim.Render(s.Shape),
				ui.SDim.Render(ui.DisplayEmail(s.Email, masked)),
				ui.SDim.Render(ui.Truncate(s.Endpoint, epMaxW)),
			})
		}
		body.WriteString(ui.RenderTable(
			[]string{"SESSION", "HW", "SHAPE", "ACCOUNT", "ENDPOINT"},
			sRows,
			[]ui.Align{ui.AlignLeft, ui.AlignLeft, ui.AlignLeft, ui.AlignLeft, ui.AlignLeft},
			innerW, 4,
		))
	}

	fmt.Println(ui.RenderCard(body.String(), cardW, ui.ColorRule))
	hints := []string{
		ui.KeyHint("agy-pro colab new --gpu L4", i18n.T("colab.hint.new")),
		ui.KeyHint("agy-pro colab run --gpu L4 a.py", i18n.T("colab.hint.run")),
		ui.KeyHint("agy-pro colab stop --all", i18n.T("colab.hint.stop_all")),
	}
	fmt.Println("  " + strings.Join(hints, ui.SDim.Render("  ·  ")))
}

// printStatusColabSummary renders an optional compact Colab summary under `agy-pro status`.
func printStatusColabSummary(v *vault.Vault, order []string, active string, masked bool, forceLive bool) {
	store := colab.NewStore(v.StateDir)
	var statuses map[string]*colab.AccountStatus
	if forceLive {
		client, _, tokProv, _, _, _ := colabEnv(v)
		ctx, stopSig := signal.NotifyContext(context.Background(), colab.CleanupSignals()...)
		defer stopSig()
		ui.StderrProgress(i18n.T("colab.status.probing", len(order)), false)
		statuses = client.ProbeAll(ctx, order, tokProv.Token, store, colab.DefaultProbeMaxWorkers, nil)
		ui.StderrProgress("", true)
		renderColabStatusCard(order, active, statuses, store, masked)
		return
	}
	// Cached passive burn-rate guard: only surface a 1-line warning if a cached snapshot knows about active VMs.
	ps := store.LoadState()
	activeVMs := 0
	burn := 0.0
	for _, e := range order {
		if st := ps.Snapshots[e]; st != nil {
			activeVMs += st.ActiveCount()
			burn += st.BurnRate()
		}
	}
	if activeVMs > 0 || burn > 0.001 {
		fmt.Printf("  %s %s\n", ui.SAmberB.Render("! Colab:"), ui.SAmber.Render(i18n.T("colab.status.burn_alert", activeVMs, burn)))
	}
}

func formatCandidateLabels(cands []colab.HardwareCandidate) string {
	labels := make([]string, 0, len(cands))
	for _, c := range cands {
		labels = append(labels, c.Label())
	}
	return strings.Join(labels, "→")
}

func resolveColabTargetAccount(
	ctx context.Context,
	client *colab.Client,
	store *colab.Store,
	tokProv *colab.VaultTokenProvider,
	order []string,
	active string,
	explicitNeedle string,
	candidates []colab.HardwareCandidate,
) (string, []colab.HardwareCandidate, error) {
	if explicitNeedle != "" {
		matched, errMsg := matchEmail(order, explicitNeedle)
		if matched == "" {
			return "", nil, fmt.Errorf("%s", errMsg)
		}
		return matched, candidates, nil
	}
	// Active-account-first: probe only the active account first to avoid scanning every account in the vault
	// when the active account already has paid CU & entitlement for the requested accelerator.
	statuses := map[string]*colab.AccountStatus{}
	if active != "" {
		st := client.ProbeAccount(ctx, active, tokProv.Token, store)
		statuses[active] = st
		if chosen, filtered, _ := colab.PickAccountForCandidates([]string{active}, active, statuses, candidates); chosen != "" {
			return chosen, filtered, nil
		}
	}
	var others []string
	for _, e := range order {
		if e != active {
			others = append(others, e)
		}
	}
	if len(others) > 0 {
		for k, v := range client.ProbeAll(ctx, others, tokProv.Token, store, colab.DefaultProbeMaxWorkers, nil) {
			statuses[k] = v
		}
	}
	chosen, filtered, note := colab.PickAccountForCandidates(order, active, statuses, candidates)
	if chosen == "" {
		return "", nil, fmt.Errorf("%s", note)
	}
	return chosen, filtered, nil
}

func provisionSession(
	ctx context.Context,
	client *colab.Client,
	store *colab.Store,
	tokProv *colab.VaultTokenProvider,
	email string,
	name string,
	candidates []colab.HardwareCandidate,
	waitReady bool,
	onProgress func(msg string),
) (*colab.SessionRecord, error) {
	if len(candidates) == 0 {
		return nil, fmt.Errorf("no hardware candidates specified")
	}
	assign, chosen, err := client.AssignFallbackWithRetry(ctx, email, candidates, tokProv.Token, colab.AssignOptions{
		OnStatus: onProgress,
	})
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(name) == "" {
		hwSlug := strings.ToLower(colab.HardwareLabel(assign.Accelerator))
		name = fmt.Sprintf("%s-%s", hwSlug, uuid.New().String()[:6])
	}
	rec := &colab.SessionRecord{
		Name:           name,
		Email:          email,
		Endpoint:       assign.Endpoint,
		URL:            assign.Proxy.URL,
		Token:          assign.Proxy.Token,
		TokenExpiresAt: assign.Proxy.ExpiresAt,
		Variant:        string(chosen.Variant),
		Accelerator:    colab.HardwareLabel(assign.Accelerator),
		Shape:          chosen.Shape.DisplayLabel(),
		CreatedAt:      time.Now().UTC(),
	}
	if err := store.PutSession(rec); err != nil {
		return nil, err
	}
	if waitReady {
		if onProgress != nil {
			onProgress(i18n.T("colab.new.waiting_ready", rec.Name, rec.Accelerator))
		}
		if err := client.WaitReady(ctx, rec, 90*time.Second); err != nil {
			return rec, err
		}
	}
	return rec, nil
}

func cmdColabNew(v *vault.Vault, args []string) int {
	var acctNeedle, gpu, tpu, sessName string
	var highMem, noProbe, asJSON bool
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Println(i18n.T("colab.new.usage"))
			return 0
		case (a == "--account" || a == "-a") && i+1 < len(args):
			acctNeedle = args[i+1]
			i++
		case strings.HasPrefix(a, "--account="):
			acctNeedle = strings.TrimPrefix(a, "--account=")
		case a == "--gpu" && i+1 < len(args):
			gpu = args[i+1]
			i++
		case strings.HasPrefix(a, "--gpu="):
			gpu = strings.TrimPrefix(a, "--gpu=")
		case a == "--tpu" && i+1 < len(args):
			tpu = args[i+1]
			i++
		case strings.HasPrefix(a, "--tpu="):
			tpu = strings.TrimPrefix(a, "--tpu=")
		case (a == "-s" || a == "--session") && i+1 < len(args):
			sessName = args[i+1]
			i++
		case strings.HasPrefix(a, "--session="):
			sessName = strings.TrimPrefix(a, "--session=")
		case a == "--high-mem":
			highMem = true
		case a == "--no-probe":
			noProbe = true
		case a == "--json":
			asJSON = true
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		}
	}

	candidates, err := colab.ResolveHardwareList(gpu, tpu, highMem)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 2
	}

	client, store, tokProv, _, order, active := colabEnv(v)
	if len(order) == 0 {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.pool_empty_short", "agy-pro auth login", "agy-pro auth import"))
		return 1
	}

	ctx, stopSig := signal.NotifyContext(context.Background(), colab.CleanupSignals()...)
	defer stopSig()

	if !asJSON {
		ui.StderrProgress(i18n.T("colab.new.selecting_account", formatCandidateLabels(candidates)), false)
	}
	email, filteredCands, err := resolveColabTargetAccount(ctx, client, store, tokProv, order, active, acctNeedle, candidates)
	if err != nil {
		ui.StderrProgress("", true)
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}

	var onProg func(string)
	if !asJSON {
		ui.StderrProgress(i18n.T("colab.new.allocating", formatCandidateLabels(filteredCands), ui.DisplayEmail(email, ui.MaskEnabled())), false)
		onProg = func(msg string) {
			ui.StderrProgress(msg, false)
		}
	}
	rec, err := provisionSession(ctx, client, store, tokProv, email, sessName, filteredCands, true, onProg)
	if err != nil {
		ui.StderrProgress("", true)
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}

	var probe *colab.HardwareProbe
	if !noProbe {
		if !asJSON {
			ui.StderrProgress(i18n.T("colab.new.probing_hw", rec.Name), false)
		}
		probe, _ = client.ProbeHardware(ctx, rec)
	}
	ui.StderrProgress("", true)

	if asJSON {
		safeRec := *rec
		safeRec.Token = ""
		safeRec.Email = ui.DisplayEmail(safeRec.Email, ui.MaskEnabled())
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{
			"session": &safeRec,
			"web_url": client.WebURL(rec.Endpoint),
			"probe":   probe,
		})
		return 0
	}

	rate := colab.EstimateHourlyRate(rec.Accelerator, highMem)
	fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("colab.new.ready", ui.SAccentB.Render(rec.Name), ui.SBold.Render(rec.Accelerator), rec.Shape, ui.DisplayEmail(rec.Email, ui.MaskEnabled())))
	if probe != nil {
		if probe.GPUName != "" {
			fmt.Printf("  %s %s (%.1f / %.1f GB VRAM, %d°C) · RAM %.1f/%.1f GB · %d vCPU · Disk %.1f GB free\n",
				ui.SHeadDim.Render("GPU:"),
				ui.SBold.Render(probe.GPUName),
				probe.VRAMUsedMB/1024, probe.VRAMTotalMB/1024, int(probe.GPUTempC),
				probe.RAMUsedGB, probe.RAMTotalGB, probe.CPUCount, probe.DiskFreeGB)
		} else {
			fmt.Printf("  %s RAM %.1f/%.1f GB · %d vCPU · Disk %.1f GB free · Python %s\n",
				ui.SHeadDim.Render("VM:"),
				probe.RAMUsedGB, probe.RAMTotalGB, probe.CPUCount, probe.DiskFreeGB, probe.PythonVer)
		}
		if probe.TorchVer != "" {
			fmt.Printf("  %s Python %s · PyTorch %s · CUDA %s\n", ui.SHeadDim.Render("Env:"), probe.PythonVer, probe.TorchVer, probe.CUDAVer)
		}
	}
	fmt.Printf("  %s %s\n", ui.SHeadDim.Render("Web:"), ui.SDim.Render(client.WebURL(rec.Endpoint)))
	if rate > 0 {
		fmt.Printf("  %s %s\n", ui.SAmber.Render("!"), i18n.T("colab.new.stop_reminder", rate, rec.Name))
	}
	return 0
}

func resolveLiveSession(
	ctx context.Context,
	client *colab.Client,
	store *colab.Store,
	tokProv *colab.VaultTokenProvider,
	order []string,
	acctNeedle string,
	sessName string,
) (*colab.SessionRecord, error) {
	emailFilter := ""
	if acctNeedle != "" {
		matched, errMsg := matchEmail(order, acctNeedle)
		if matched == "" {
			return nil, fmt.Errorf("%s", errMsg)
		}
		emailFilter = matched
	}

	// Fast path: check local store first, then refresh proxy token if nearing expiry.
	local := store.ListSessionsSorted(emailFilter)
	if len(local) > 0 {
		if rec, err := colab.ResolveSession(local, sessName); err == nil {
			fresh, fErr := client.EnsureSessionFresh(ctx, rec, tokProv.Token, store)
			if fErr == nil {
				return fresh, nil
			}
		}
	}

	// Sync from server across target account(s)
	targets := order
	if emailFilter != "" {
		targets = []string{emailFilter}
	}
	synced, _ := client.SyncAllAccounts(ctx, targets, tokProv.Token, store)
	return colab.ResolveSession(synced, sessName)
}

func cmdColabSessions(v *vault.Vault, args []string) int {
	var acctNeedle string
	var asJSON bool
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Println("Usage: agy-pro colab sessions [--account <acct>] [--json]")
			return 0
		case (a == "--account" || a == "-a") && i+1 < len(args):
			acctNeedle = args[i+1]
			i++
		case strings.HasPrefix(a, "--account="):
			acctNeedle = strings.TrimPrefix(a, "--account=")
		case a == "--json":
			asJSON = true
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		}
	}
	client, store, tokProv, _, order, _ := colabEnv(v)
	targets := order
	if acctNeedle != "" {
		matched, errMsg := matchEmail(order, acctNeedle)
		if matched == "" {
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), errMsg)
			return 2
		}
		targets = []string{matched}
	}
	ctx, stopSig := signal.NotifyContext(context.Background(), colab.CleanupSignals()...)
	defer stopSig()

	if !asJSON {
		ui.StderrProgress(i18n.T("colab.sessions.syncing"), false)
	}
	list, _ := client.SyncAllAccounts(ctx, targets, tokProv.Token, store)
	if !asJSON {
		ui.StderrProgress("", true)
	}
	if asJSON {
		masked := ui.MaskEnabled()
		safeList := make([]*colab.SessionRecord, 0, len(list))
		for _, s := range list {
			if s == nil {
				continue
			}
			cp := *s
			cp.Token = ""
			cp.Email = ui.DisplayEmail(cp.Email, masked)
			safeList = append(safeList, &cp)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(safeList)
		return 0
	}
	if len(list) == 0 {
		fmt.Println(ui.SDim.Render(i18n.T("colab.sessions.empty")))
		return 0
	}
	rows := make([][]string, 0, len(list))
	for _, s := range list {
		rows = append(rows, []string{
			ui.SAccentB.Render(s.Name),
			ui.SBold.Render(s.Accelerator),
			ui.SDim.Render(s.Shape),
			ui.DisplayEmail(s.Email, ui.MaskEnabled()),
			ui.SDim.Render(s.Endpoint),
		})
	}
	fmt.Println(ui.RenderTable(
		[]string{"SESSION", "HW", "SHAPE", "ACCOUNT", "ENDPOINT"},
		rows,
		[]ui.Align{ui.AlignLeft, ui.AlignLeft, ui.AlignLeft, ui.AlignLeft, ui.AlignLeft},
		ui.TerminalColumns(100), 4,
	))
	return 0
}

func cmdColabExec(v *vault.Vault, args []string) int {
	var acctNeedle, sessName, filePath, inlineCode string
	var timeout time.Duration
	var autoStop bool
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Println(i18n.T("colab.exec.usage"))
			return 0
		case (a == "--account" || a == "-a") && i+1 < len(args):
			acctNeedle = args[i+1]
			i++
		case strings.HasPrefix(a, "--account="):
			acctNeedle = strings.TrimPrefix(a, "--account=")
		case (a == "-s" || a == "--session") && i+1 < len(args):
			sessName = args[i+1]
			i++
		case strings.HasPrefix(a, "--session="):
			sessName = strings.TrimPrefix(a, "--session=")
		case (a == "-f" || a == "--file") && i+1 < len(args):
			filePath = args[i+1]
			i++
		case strings.HasPrefix(a, "--file="):
			filePath = strings.TrimPrefix(a, "--file=")
		case (a == "-c" || a == "--code") && i+1 < len(args):
			inlineCode = args[i+1]
			i++
		case strings.HasPrefix(a, "--code="):
			inlineCode = strings.TrimPrefix(a, "--code=")
		case a == "--timeout" && i+1 < len(args):
			d, err := time.ParseDuration(args[i+1])
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s invalid --timeout %q: %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), args[i+1], err)
				return 2
			}
			timeout = d
			i++
		case strings.HasPrefix(a, "--timeout="):
			val := strings.TrimPrefix(a, "--timeout=")
			d, err := time.ParseDuration(val)
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s invalid --timeout %q: %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), val, err)
				return 2
			}
			timeout = d
		case a == "--auto-stop":
			autoStop = true
		default:
			if !strings.HasPrefix(a, "-") && inlineCode == "" && filePath == "" {
				inlineCode = a
			} else {
				fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
				return 2
			}
		}
	}

	code := inlineCode
	if filePath != "" {
		raw, err := os.ReadFile(filePath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
			return 1
		}
		code = colab.WrapScriptForRun(string(raw), filepath.Base(filePath), nil)
	} else if code == "" {
		raw, err := io.ReadAll(os.Stdin)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
			return 1
		}
		code = string(raw)
	}
	if strings.TrimSpace(code) == "" {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("colab.exec.empty_code"))
		return 2
	}

	client, store, tokProv, _, order, _ := colabEnv(v)
	ctx, stopSig := signal.NotifyContext(context.Background(), colab.CleanupSignals()...)
	defer stopSig()

	sess, err := resolveLiveSession(ctx, client, store, tokProv, order, acctNeedle, sessName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}

	if autoStop {
		defer func() {
			stopCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			after, sErr := client.StopEndpoint(stopCtx, sess.Email, sess.Endpoint, tokProv.Token, store)
			if sErr != nil {
				fmt.Fprintf(os.Stderr, "%s auto-stop failed: %v\n", ui.SAmberB.Render("!"), sErr)
				return
			}
			burn := 0.0
			if after != nil {
				burn = after.BurnRate()
			}
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SGoodB.Render("✓"), i18n.T("colab.stop.verified_one", sess.Name, burn))
		}()
	}

	res, err := client.Execute(ctx, sess, code, colab.ExecOptions{
		Timeout: timeout,
		Store:   store,
		OnStdout: func(chunk string) {
			_, _ = os.Stdout.WriteString(chunk)
		},
		OnStderr: func(chunk string) {
			_, _ = os.Stderr.WriteString(chunk)
		},
		KeepAlive: func(kaCtx context.Context) {
			if tok, tErr := tokProv.Token(kaCtx, sess.Email, false); tErr == nil {
				_ = client.KeepAlive(kaCtx, tok, sess.Endpoint)
			}
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	if res.Result != "" && res.Stdout == "" {
		fmt.Println(res.Result)
	}
	return res.ExitCode
}

type downloadSpec struct {
	remote string
	local  string
}

func cmdColabRun(v *vault.Vault, args []string) int {
	var acctNeedle, gpu, tpu, sessName, outNBPath string
	var highMem, keep, inPlace, allowErrors bool
	var timeout time.Duration
	var downloads []downloadSpec
	var scriptPath string
	var scriptArgs []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		if scriptPath != "" {
			scriptArgs = append(scriptArgs, a)
			continue
		}
		if a == "--" {
			if i+1 < len(args) {
				scriptPath = args[i+1]
				scriptArgs = append(scriptArgs, args[i+2:]...)
			}
			break
		}
		switch {
		case a == "-h" || a == "--help":
			fmt.Println(i18n.T("colab.run.usage"))
			return 0
		case (a == "--account" || a == "-a") && i+1 < len(args):
			acctNeedle = args[i+1]
			i++
		case strings.HasPrefix(a, "--account="):
			acctNeedle = strings.TrimPrefix(a, "--account=")
		case a == "--gpu" && i+1 < len(args):
			gpu = args[i+1]
			i++
		case strings.HasPrefix(a, "--gpu="):
			gpu = strings.TrimPrefix(a, "--gpu=")
		case a == "--tpu" && i+1 < len(args):
			tpu = args[i+1]
			i++
		case strings.HasPrefix(a, "--tpu="):
			tpu = strings.TrimPrefix(a, "--tpu=")
		case (a == "-s" || a == "--session") && i+1 < len(args):
			sessName = args[i+1]
			i++
		case strings.HasPrefix(a, "--session="):
			sessName = strings.TrimPrefix(a, "--session=")
		case a == "--high-mem":
			highMem = true
		case a == "--keep":
			keep = true
		case (a == "--out" || a == "-o") && i+1 < len(args):
			outNBPath = args[i+1]
			i++
		case strings.HasPrefix(a, "--out="):
			outNBPath = strings.TrimPrefix(a, "--out=")
		case a == "--in-place":
			inPlace = true
		case a == "--allow-errors":
			allowErrors = true
		case a == "--timeout" && i+1 < len(args):
			d, err := time.ParseDuration(args[i+1])
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s invalid --timeout %q: %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), args[i+1], err)
				return 2
			}
			timeout = d
			i++
		case strings.HasPrefix(a, "--timeout="):
			val := strings.TrimPrefix(a, "--timeout=")
			d, err := time.ParseDuration(val)
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s invalid --timeout %q: %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), val, err)
				return 2
			}
			timeout = d
		case a == "--download" && i+1 < len(args):
			rem, loc, _ := strings.Cut(args[i+1], ":")
			downloads = append(downloads, downloadSpec{remote: rem, local: loc})
			i++
		case strings.HasPrefix(a, "--download="):
			val := strings.TrimPrefix(a, "--download=")
			rem, loc, _ := strings.Cut(val, ":")
			downloads = append(downloads, downloadSpec{remote: rem, local: loc})
		default:
			if strings.HasPrefix(a, "-") {
				fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
				return 2
			}
			scriptPath = a
		}
	}

	if scriptPath == "" {
		fmt.Println(i18n.T("colab.run.usage"))
		return 2
	}
	// Validate script or notebook exists (and parses if .ipynb) BEFORE allocating a billable GPU VM!
	rawScript, err := os.ReadFile(scriptPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	isNotebook := strings.HasSuffix(strings.ToLower(scriptPath), ".ipynb")
	if isNotebook {
		if len(scriptArgs) > 0 {
			fmt.Fprintf(os.Stderr, "%s notebook runs do not accept trailing arguments (%s); place flags such as --gpu or --in-place before the .ipynb path\n",
				ui.SRedB.Render(i18n.T("common.error_prefix")), strings.Join(scriptArgs, " "))
			return 2
		}
		if _, nbErr := colab.ValidateNotebookJSON(rawScript); nbErr != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), nbErr)
			return 2
		}
	}

	candidates, err := colab.ResolveHardwareList(gpu, tpu, highMem)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 2
	}

	client, store, tokProv, _, order, active := colabEnv(v)
	if len(order) == 0 {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.pool_empty_short", "agy-pro auth login", "agy-pro auth import"))
		return 1
	}

	ctx, stopSig := signal.NotifyContext(context.Background(), colab.CleanupSignals()...)
	defer stopSig()

	ui.StderrProgress(i18n.T("colab.new.selecting_account", formatCandidateLabels(candidates)), false)
	email, filteredCands, err := resolveColabTargetAccount(ctx, client, store, tokProv, order, active, acctNeedle, candidates)
	if err != nil {
		ui.StderrProgress("", true)
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}

	ui.StderrProgress(i18n.T("colab.new.allocating", formatCandidateLabels(filteredCands), ui.DisplayEmail(email, ui.MaskEnabled())), false)
	rec, err := provisionSession(ctx, client, store, tokProv, email, sessName, filteredCands, true, func(msg string) {
		ui.StderrProgress(msg, false)
	})
	ui.StderrProgress("", true)
	if err != nil {
		if rec != nil && !keep {
			stopCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			_, _ = client.StopEndpoint(stopCtx, rec.Email, rec.Endpoint, tokProv.Token, store)
			cancel()
		}
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}

	// Guaranteed cleanup even on script error or Ctrl+C unless --keep
	if !keep {
		defer func() {
			ui.StderrProgress(i18n.T("colab.stop.stopping", rec.Name), false)
			stopCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			after, sErr := client.StopEndpoint(stopCtx, rec.Email, rec.Endpoint, tokProv.Token, store)
			cancel()
			ui.StderrProgress("", true)
			if sErr != nil {
				fmt.Fprintf(os.Stderr, "%s failed to stop %s: %v (run `agy-pro colab stop --all`)\n", ui.SRedB.Render("!"), rec.Name, sErr)
				return
			}
			burn := 0.0
			bal := 0.0
			if after != nil && after.CCU != nil {
				burn = after.BurnRate()
				bal = after.CCU.CurrentBalance
			}
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SGoodB.Render("✓"), i18n.T("colab.run.cleaned", rec.Name, bal, burn))
		}()
	}

	fmt.Fprintf(os.Stderr, "%s %s\n", ui.SGoodB.Render("▸"), i18n.T("colab.run.started", rec.Name, rec.Accelerator, filepath.Base(scriptPath)))
	keepAliveFn := func(kaCtx context.Context) {
		if tok, tErr := tokProv.Token(kaCtx, rec.Email, false); tErr == nil {
			_ = client.KeepAlive(kaCtx, tok, rec.Endpoint)
		}
	}

	exitCode := 0
	if isNotebook {
		nbRes, nbErr := client.ExecuteNotebook(ctx, rec, rawScript, colab.NotebookOptions{
			AllowErrors: allowErrors,
			ExecTimeout: timeout,
			Store:       store,
			OnCellStart: func(idx, total int) {
				fmt.Fprintf(os.Stderr, "  %s cell %d/%d...\n", ui.SHeadDim.Render("▸"), idx, total)
			},
			OnStdout: func(chunk string) {
				_, _ = os.Stdout.WriteString(chunk)
			},
			OnStderr: func(chunk string) {
				_, _ = os.Stderr.WriteString(chunk)
			},
			KeepAlive: keepAliveFn,
		})
		if nbRes != nil && len(nbRes.OutputJSON) > 0 {
			dstNB := outNBPath
			if dstNB == "" {
				if inPlace {
					dstNB = scriptPath
					if resolved, rErr := filepath.EvalSymlinks(dstNB); rErr == nil && resolved != "" {
						dstNB = resolved
					}
				} else {
					ext := filepath.Ext(scriptPath)
					dstNB = strings.TrimSuffix(scriptPath, ext) + ".out" + ext
				}
			}
			if wErr := vault.AtomicWriteFile(dstNB, nbRes.OutputJSON, 0o644); wErr != nil {
				fmt.Fprintf(os.Stderr, "%s write output notebook %s: %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), dstNB, wErr)
				return 1
			}
			fmt.Fprintf(os.Stderr, "%s Saved executed notebook -> %s (%d/%d cells, %d failed)\n",
				ui.SGoodB.Render("✓"), ui.SBold.Render(dstNB), nbRes.ExecutedCells, nbRes.TotalCodeCells, nbRes.FailedCells)
		}
		if nbErr != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), nbErr)
			return 1
		}
		if nbRes != nil {
			exitCode = nbRes.ExitCode
		}
	} else {
		wrapped := colab.WrapScriptForRun(string(rawScript), filepath.Base(scriptPath), scriptArgs)
		res, err := client.Execute(ctx, rec, wrapped, colab.ExecOptions{
			Timeout: timeout,
			Store:   store,
			OnStdout: func(chunk string) {
				_, _ = os.Stdout.WriteString(chunk)
			},
			OnStderr: func(chunk string) {
				_, _ = os.Stderr.WriteString(chunk)
			},
			KeepAlive: keepAliveFn,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
			return 1
		}
		exitCode = res.ExitCode
	}

	for _, dl := range downloads {
		loc := dl.local
		if loc == "" {
			loc = path.Base(colab.NormalizeRemotePath(dl.remote))
		}
		ui.StderrProgress(i18n.T("colab.file.downloading", dl.remote, loc), false)
		n, dErr := client.DownloadFile(ctx, rec, dl.remote, loc)
		ui.StderrProgress("", true)
		if dErr != nil {
			fmt.Fprintf(os.Stderr, "%s download %s failed: %v\n", ui.SAmberB.Render("!"), dl.remote, dErr)
		} else {
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SGoodB.Render("✓"), i18n.T("colab.file.downloaded", dl.remote, loc, n))
		}
	}

	if keep {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SAmber.Render("!"), i18n.T("colab.run.kept", rec.Name, rec.Name))
	}
	return exitCode
}

func cmdColabSSH(v *vault.Vault, args []string) int {
	var acctNeedle, sessName, gpu, tpu, identity, sshMode string
	var highMem, rmOnExit, proxyMode bool
	var remoteCmd []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			remoteCmd = append(remoteCmd, args[i+1:]...)
			break
		}
		switch {
		case a == "-h" || a == "--help":
			fmt.Println(i18n.T("colab.ssh.usage"))
			return 0
		case (a == "--account" || a == "-a") && i+1 < len(args):
			acctNeedle = args[i+1]
			i++
		case strings.HasPrefix(a, "--account="):
			acctNeedle = strings.TrimPrefix(a, "--account=")
		case (a == "-s" || a == "--session") && i+1 < len(args):
			sessName = args[i+1]
			i++
		case strings.HasPrefix(a, "--session="):
			sessName = strings.TrimPrefix(a, "--session=")
		case a == "--gpu" && i+1 < len(args):
			gpu = args[i+1]
			i++
		case strings.HasPrefix(a, "--gpu="):
			gpu = strings.TrimPrefix(a, "--gpu=")
		case a == "--tpu" && i+1 < len(args):
			tpu = args[i+1]
			i++
		case strings.HasPrefix(a, "--tpu="):
			tpu = strings.TrimPrefix(a, "--tpu=")
		case (a == "-i" || a == "--identity") && i+1 < len(args):
			identity = args[i+1]
			i++
		case strings.HasPrefix(a, "--identity="):
			identity = strings.TrimPrefix(a, "--identity=")
		case a == "--high-mem":
			highMem = true
		case a == "--rm":
			rmOnExit = true
		case a == "--proxy-mode":
			proxyMode = true
		case a == "--ssh-mode" && i+1 < len(args):
			sshMode = args[i+1]
			i++
		case strings.HasPrefix(a, "--ssh-mode="):
			sshMode = strings.TrimPrefix(a, "--ssh-mode=")
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		}
	}

	client, store, tokProv, _, order, active := colabEnv(v)
	ctx, stopSig := signal.NotifyContext(context.Background(), colab.CleanupSignals()...)
	defer stopSig()

	var sess *colab.SessionRecord
	var err error

	// If --gpu/--tpu is explicitly requested without -s, allocate a matching runtime directly
	// rather than silently attaching to an unrelated existing CPU/GPU session.
	explicitNewHW := sessName == "" && (gpu != "" || tpu != "")
	if !explicitNewHW {
		sess, err = resolveLiveSession(ctx, client, store, tokProv, order, acctNeedle, sessName)
	}
	shouldAutoCreate := explicitNewHW ||
		(err != nil && (gpu != "" || tpu != "" || (len(remoteCmd) == 0 && (sessName != "" || len(store.ListSessionsSorted("")) == 0))))
	if shouldAutoCreate {
		candidates, hErr := colab.ResolveHardwareList(gpu, tpu, highMem)
		if hErr != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), hErr)
			return 2
		}
		email, filteredCands, aErr := resolveColabTargetAccount(ctx, client, store, tokProv, order, active, acctNeedle, candidates)
		if aErr != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), aErr)
			return 1
		}
		fmt.Fprintf(os.Stderr, "[colab] allocating %s runtime on %s...\n", formatCandidateLabels(filteredCands), ui.DisplayEmail(email, ui.MaskEnabled()))
		sess, err = provisionSession(ctx, client, store, tokProv, email, sessName, filteredCands, true, func(msg string) {
			fmt.Fprintf(os.Stderr, "[colab] %s\n", msg)
		})
		if err != nil && sess != nil && rmOnExit {
			stopCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			_, _ = client.StopEndpoint(stopCtx, sess.Email, sess.Endpoint, tokProv.Token, store)
			cancel()
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}

	if rmOnExit {
		defer func() {
			stopCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			_, _ = client.StopEndpoint(stopCtx, sess.Email, sess.Endpoint, tokProv.Token, store)
			cancel()
			fmt.Fprintf(os.Stderr, "[colab] stopped runtime %s\n", sess.Name)
		}()
	}

	if proxyMode {
		pubkey, _, kErr := colab.ResolveSSHIdentity(identity)
		if kErr != nil {
			fmt.Fprintf(os.Stderr, "[colab] %v\n", kErr)
			return 2
		}
		if sshMode == "" {
			sshMode = "proxy"
		}
		wsURL, uErr := colab.BuildSSHWSURL(sess, sshMode)
		if uErr != nil {
			fmt.Fprintf(os.Stderr, "[colab] %v\n", uErr)
			return 1
		}
		conn, dErr := colab.DialSSHWS(ctx, wsURL, pubkey)
		if dErr != nil {
			fmt.Fprintf(os.Stderr, "[colab] %v\n", dErr)
			return 1
		}
		if bErr := colab.BridgeSSHStdio(ctx, conn, os.Stdin, os.Stdout); bErr != nil {
			return 1
		}
		return 0
	}

	code, rErr := colab.RunOpenSSH(ctx, colab.SSHRunOptions{
		Session:   sess,
		Identity:  identity,
		StateDir:  v.StateDir,
		RemoteCmd: remoteCmd,
	})
	if rErr != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), rErr)
	}
	return code
}

func parseSessionFileArgs(args []string) (acctNeedle, sessName string, pos []string, help bool, errMsg string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			return "", "", nil, true, ""
		case (a == "--account" || a == "-a") && i+1 < len(args):
			acctNeedle = args[i+1]
			i++
		case strings.HasPrefix(a, "--account="):
			acctNeedle = strings.TrimPrefix(a, "--account=")
		case (a == "-s" || a == "--session") && i+1 < len(args):
			sessName = args[i+1]
			i++
		case strings.HasPrefix(a, "--session="):
			sessName = strings.TrimPrefix(a, "--session=")
		case strings.HasPrefix(a, "-"):
			return "", "", nil, false, i18n.T("common.unknown_flag", a)
		default:
			pos = append(pos, a)
		}
	}
	return acctNeedle, sessName, pos, false, ""
}

func cmdColabLS(v *vault.Vault, args []string) int {
	acctNeedle, sessName, pos, help, errMsg := parseSessionFileArgs(args)
	if help {
		fmt.Println("Usage: agy-pro colab ls [-s <session>] [--account <acct>] [remote_path]")
		return 0
	}
	if errMsg != "" {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), errMsg)
		return 2
	}
	remotePath := "content"
	if len(pos) > 0 {
		remotePath = pos[0]
	}
	client, store, tokProv, _, order, _ := colabEnv(v)
	ctx, stopSig := signal.NotifyContext(context.Background(), colab.CleanupSignals()...)
	defer stopSig()
	sess, err := resolveLiveSession(ctx, client, store, tokProv, order, acctNeedle, sessName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	entries, err := client.ListDir(ctx, sess, remotePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	if len(entries) == 0 {
		fmt.Println(ui.SDim.Render("(empty)"))
		return 0
	}
	rows := make([][]string, 0, len(entries))
	for _, e := range entries {
		name := e.Name
		sizeStr := fmtBytes(e.Size)
		if e.Type == "directory" {
			name = ui.SAccentB.Render(e.Name + "/")
			sizeStr = ui.SDim.Render("-")
		}
		rows = append(rows, []string{name, ui.SDim.Render(e.Type), sizeStr, ui.SDim.Render("/" + e.Path)})
	}
	fmt.Println(ui.RenderTable(
		[]string{"NAME", "TYPE", "SIZE", "PATH"},
		rows,
		[]ui.Align{ui.AlignLeft, ui.AlignLeft, ui.AlignRight, ui.AlignLeft},
		ui.TerminalColumns(100), 3,
	))
	return 0
}

func cmdColabUpload(v *vault.Vault, args []string) int {
	acctNeedle, sessName, pos, help, errMsg := parseSessionFileArgs(args)
	if help || len(pos) == 0 {
		fmt.Println("Usage: agy-pro colab upload [-s <session>] [--account <acct>] <local_file> [remote_path]")
		if help {
			return 0
		}
		return 2
	}
	if errMsg != "" {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), errMsg)
		return 2
	}
	localPath := pos[0]
	remotePath := "content/" + filepath.Base(localPath)
	if len(pos) > 1 {
		remotePath = pos[1]
	}
	client, store, tokProv, _, order, _ := colabEnv(v)
	ctx, stopSig := signal.NotifyContext(context.Background(), colab.CleanupSignals()...)
	defer stopSig()
	sess, err := resolveLiveSession(ctx, client, store, tokProv, order, acctNeedle, sessName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	ui.StderrProgress(i18n.T("colab.file.uploading", localPath, remotePath), false)
	err = client.UploadFile(ctx, sess, localPath, remotePath)
	ui.StderrProgress("", true)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("colab.file.uploaded", localPath, "/"+colab.NormalizeRemotePath(remotePath)))
	return 0
}

func cmdColabDownload(v *vault.Vault, args []string) int {
	acctNeedle, sessName, pos, help, errMsg := parseSessionFileArgs(args)
	if help || len(pos) == 0 {
		fmt.Println("Usage: agy-pro colab download [-s <session>] [--account <acct>] <remote_path> [local_path]")
		if help {
			return 0
		}
		return 2
	}
	if errMsg != "" {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), errMsg)
		return 2
	}
	remotePath := pos[0]
	localPath := path.Base(colab.NormalizeRemotePath(remotePath))
	if len(pos) > 1 {
		localPath = pos[1]
	}
	client, store, tokProv, _, order, _ := colabEnv(v)
	ctx, stopSig := signal.NotifyContext(context.Background(), colab.CleanupSignals()...)
	defer stopSig()
	sess, err := resolveLiveSession(ctx, client, store, tokProv, order, acctNeedle, sessName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	ui.StderrProgress(i18n.T("colab.file.downloading", remotePath, localPath), false)
	n, err := client.DownloadFile(ctx, sess, remotePath, localPath)
	ui.StderrProgress("", true)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("colab.file.downloaded", remotePath, localPath, n))
	return 0
}

func cmdColabRM(v *vault.Vault, args []string) int {
	acctNeedle, sessName, pos, help, errMsg := parseSessionFileArgs(args)
	if help || len(pos) == 0 {
		fmt.Println("Usage: agy-pro colab rm [-s <session>] [--account <acct>] <remote_path>")
		if help {
			return 0
		}
		return 2
	}
	if errMsg != "" {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), errMsg)
		return 2
	}
	client, store, tokProv, _, order, _ := colabEnv(v)
	ctx, stopSig := signal.NotifyContext(context.Background(), colab.CleanupSignals()...)
	defer stopSig()
	sess, err := resolveLiveSession(ctx, client, store, tokProv, order, acctNeedle, sessName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	if err := client.DeletePath(ctx, sess, pos[0]); err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	fmt.Printf("%s removed /%s\n", ui.SGoodB.Render("✓"), colab.NormalizeRemotePath(pos[0]))
	return 0
}

func cmdColabStop(v *vault.Vault, args []string) int {
	var acctNeedle, sessName string
	var stopAll bool
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Println(i18n.T("colab.stop.usage"))
			return 0
		case (a == "--account" || a == "-a") && i+1 < len(args):
			acctNeedle = args[i+1]
			i++
		case strings.HasPrefix(a, "--account="):
			acctNeedle = strings.TrimPrefix(a, "--account=")
		case (a == "-s" || a == "--session") && i+1 < len(args):
			sessName = args[i+1]
			i++
		case strings.HasPrefix(a, "--session="):
			sessName = strings.TrimPrefix(a, "--session=")
		case a == "--all":
			stopAll = true
		default:
			if !strings.HasPrefix(a, "-") && sessName == "" {
				sessName = a
			} else {
				fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
				return 2
			}
		}
	}

	client, store, tokProv, _, order, _ := colabEnv(v)
	ctx, stopSig := signal.NotifyContext(context.Background(), colab.CleanupSignals()...)
	defer stopSig()

	if stopAll {
		targets := order
		if acctNeedle != "" {
			matched, errMsg := matchEmail(order, acctNeedle)
			if matched == "" {
				fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), errMsg)
				return 2
			}
			targets = []string{matched}
		}
		totalStopped := 0
		hadErr := false
		for _, e := range targets {
			ui.StderrProgress(i18n.T("colab.stop.checking", ui.DisplayEmail(e, ui.MaskEnabled())), false)
			n, after, err := client.StopAllForAccount(ctx, e, tokProv.Token, store)
			ui.StderrProgress("", true)
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s %s: %v\n", ui.SAmberB.Render("!"), ui.DisplayEmail(e, ui.MaskEnabled()), err)
				hadErr = true
				continue
			}
			totalStopped += n
			if n > 0 {
				burn := 0.0
				if after != nil {
					burn = after.BurnRate()
				}
				fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("colab.stop.verified_acct", ui.DisplayEmail(e, ui.MaskEnabled()), n, burn))
			}
		}
		if totalStopped == 0 && !hadErr {
			fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("colab.stop.none_running"))
		}
		if hadErr {
			return 1
		}
		return 0
	}

	sess, err := resolveLiveSession(ctx, client, store, tokProv, order, acctNeedle, sessName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	ui.StderrProgress(i18n.T("colab.stop.stopping", sess.Name), false)
	after, err := client.StopEndpoint(ctx, sess.Email, sess.Endpoint, tokProv.Token, store)
	ui.StderrProgress("", true)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	burn := 0.0
	if after != nil {
		burn = after.BurnRate()
	}
	fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("colab.stop.verified_one", sess.Name, burn))
	return 0
}

func cmdColabURL(v *vault.Vault, args []string) int {
	acctNeedle, sessName, pos, help, errMsg := parseSessionFileArgs(args)
	if help {
		fmt.Println("Usage: agy-pro colab url [-s <session>] [--account <acct>]")
		return 0
	}
	if errMsg != "" {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), errMsg)
		return 2
	}
	if sessName == "" && len(pos) > 0 {
		sessName = pos[0]
	}
	client, store, tokProv, _, order, _ := colabEnv(v)
	ctx, stopSig := signal.NotifyContext(context.Background(), colab.CleanupSignals()...)
	defer stopSig()
	sess, err := resolveLiveSession(ctx, client, store, tokProv, order, acctNeedle, sessName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	fmt.Println(client.WebURL(sess.Endpoint))
	return 0
}

func cmdColabBilling(v *vault.Vault, args []string) int {
	var acctNeedle string
	day := -1
	grant := 0.0
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Println("Usage: agy-pro colab billing [--account <acct>] --day <1-31> [--grant <CU>]")
			return 0
		case (a == "--account" || a == "-a") && i+1 < len(args):
			acctNeedle = args[i+1]
			i++
		case strings.HasPrefix(a, "--account="):
			acctNeedle = strings.TrimPrefix(a, "--account=")
		case a == "--day" && i+1 < len(args):
			n, err := strconv.Atoi(args[i+1])
			if err != nil || n < 1 || n > 31 {
				fmt.Fprintf(os.Stderr, "%s --day must be 1..31\n", ui.SRedB.Render(i18n.T("common.error_prefix")))
				return 2
			}
			day = n
			i++
		case strings.HasPrefix(a, "--day="):
			n, err := strconv.Atoi(strings.TrimPrefix(a, "--day="))
			if err != nil || n < 1 || n > 31 {
				fmt.Fprintf(os.Stderr, "%s --day must be 1..31\n", ui.SRedB.Render(i18n.T("common.error_prefix")))
				return 2
			}
			day = n
		case a == "--grant" && i+1 < len(args):
			g, err := strconv.ParseFloat(args[i+1], 64)
			if err != nil || g <= 0 {
				fmt.Fprintf(os.Stderr, "%s --grant must be > 0\n", ui.SRedB.Render(i18n.T("common.error_prefix")))
				return 2
			}
			grant = g
			i++
		case strings.HasPrefix(a, "--grant="):
			g, err := strconv.ParseFloat(strings.TrimPrefix(a, "--grant="), 64)
			if err != nil || g <= 0 {
				fmt.Fprintf(os.Stderr, "%s --grant must be > 0\n", ui.SRedB.Render(i18n.T("common.error_prefix")))
				return 2
			}
			grant = g
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		}
	}
	if day < 1 && grant <= 0 {
		fmt.Println("Usage: agy-pro colab billing [--account <acct>] --day <1-31> [--grant <CU>]")
		return 2
	}
	_, store, _, _, order, active := colabEnv(v)
	target := active
	if acctNeedle != "" {
		matched, errMsg := matchEmail(order, acctNeedle)
		if matched == "" {
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), errMsg)
			return 2
		}
		target = matched
	}
	if target == "" {
		fmt.Fprintf(os.Stderr, "%s no account selected\n", ui.SRedB.Render(i18n.T("common.error_prefix")))
		return 1
	}
	var savedDay int
	var savedGrant float64
	if err := store.UpdateState(func(ps *colab.PersistedState) {
		b := ps.Billing[target]
		if b == nil {
			b = &colab.AccountBilling{}
			ps.Billing[target] = b
		}
		if day >= 1 {
			b.BillingDay = day
			b.BillingDaySource = "manual"
		}
		if grant > 0 {
			b.MonthlyGrantUnits = grant
		}
		savedDay = b.BillingDay
		savedGrant = b.MonthlyGrantUnits
		if savedGrant <= 0 {
			savedGrant = colab.DefaultMonthlyGrantCU
		}
	}); err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("colab.billing.saved", ui.DisplayEmail(target, ui.MaskEnabled()), savedDay, savedGrant))
	return 0
}

func cmdColabRates() int {
	rows := make([][]string, 0, len(colab.HardwareCatalog))
	for _, h := range colab.HardwareCatalog {
		hmRate := ui.SDim.Render("-")
		if h.SupportsHighMem && h.RateHighMem > 0 {
			hmRate = fmt.Sprintf("%.2f/h", h.RateHighMem)
		}
		rows = append(rows, []string{
			ui.SBold.Render(h.Name),
			ui.SDim.Render(strings.ToUpper(h.Category)),
			h.VRAM,
			ui.SDim.Render(h.RAMStandard),
			ui.SAccentB.Render(fmt.Sprintf("%.2f/h", h.RateStandard)),
			hmRate,
			ui.SDim.Render(h.Note),
		})
	}
	fmt.Println(ui.RenderTable(
		[]string{"MODEL", "TYPE", "VRAM", "RAM", "STD CU/H", "HI-MEM", "NOTE"},
		rows,
		[]ui.Align{ui.AlignLeft, ui.AlignLeft, ui.AlignLeft, ui.AlignLeft, ui.AlignRight, ui.AlignRight, ui.AlignLeft},
		ui.TerminalColumns(110), 6,
	))
	return 0
}

func cmdColabWatch(v *vault.Vault, args []string) int {
	interval := 5 * time.Minute
	var autoStopIdle time.Duration
	once := false
	allAccounts := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Println("Usage: agy-pro colab watch [--interval 5m] [--auto-stop-idle 20m] [--once] [--all-accounts]")
			return 0
		case a == "--once":
			once = true
		case a == "--all-accounts":
			allAccounts = true
		case a == "--auto-stop-idle" && i+1 < len(args):
			d, err := time.ParseDuration(args[i+1])
			if err != nil || d < 2*time.Minute {
				fmt.Fprintf(os.Stderr, "%s --auto-stop-idle must be >= 2m\n", ui.SRedB.Render(i18n.T("common.error_prefix")))
				return 2
			}
			autoStopIdle = d
			i++
		case strings.HasPrefix(a, "--auto-stop-idle="):
			d, err := time.ParseDuration(strings.TrimPrefix(a, "--auto-stop-idle="))
			if err != nil || d < 2*time.Minute {
				fmt.Fprintf(os.Stderr, "%s --auto-stop-idle must be >= 2m\n", ui.SRedB.Render(i18n.T("common.error_prefix")))
				return 2
			}
			autoStopIdle = d
		case a == "--interval" && i+1 < len(args):
			d, err := time.ParseDuration(args[i+1])
			if err != nil || d < 30*time.Second {
				fmt.Fprintf(os.Stderr, "%s --interval must be >= 30s\n", ui.SRedB.Render(i18n.T("common.error_prefix")))
				return 2
			}
			interval = d
			i++
		case strings.HasPrefix(a, "--interval="):
			d, err := time.ParseDuration(strings.TrimPrefix(a, "--interval="))
			if err != nil || d < 30*time.Second {
				fmt.Fprintf(os.Stderr, "%s --interval must be >= 30s\n", ui.SRedB.Render(i18n.T("common.error_prefix")))
				return 2
			}
			interval = d
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		}
	}

	st := v.LoadState()
	notifier := runner.NewNotifier(!st.NotifyDisabled, 0)
	ctx, stopSig := signal.NotifyContext(context.Background(), colab.CleanupSignals()...)
	defer stopSig()

	checkOnce := func() {
		client, store, tokProv, _, order, _ := colabEnv(v)
		if len(order) == 0 {
			return
		}
		targets := order
		if !allAccounts {
			// Default safe mode: only probe accounts that locally have active sessions or cached burn.
			// Makes ZERO network requests when no Colab VM is active!
			targets = colab.ActiveWatchEmails(store, order)
			if len(targets) == 0 {
				return
			}
		}
		pCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
		statuses := client.ProbeAll(pCtx, targets, tokProv.Token, store, colab.DefaultProbeMaxWorkers, nil)
		cancel()

		// Optional idle auto-stop cost guard: inspect live Jupyter kernel state and terminate VMs
		// that have been continuously idle longer than autoStopIdle.
		if autoStopIdle > 0 {
			for _, rec := range store.ListSessionsSorted("") {
				if rec == nil {
					continue
				}
				fCtx, fCancel := context.WithTimeout(ctx, 20*time.Second)
				fresh, fErr := client.EnsureSessionFresh(fCtx, rec, tokProv.Token, store)
				fCancel()
				if fErr != nil || fresh == nil {
					continue
				}
				rep, kErr := client.InspectKernelIdle(ctx, fresh, time.Time{})
				if kErr != nil || rep == nil || !rep.Idle || rep.IdleFor < autoStopIdle {
					continue
				}
				stopCtx, sCancel := context.WithTimeout(ctx, 30*time.Second)
				after, sErr := client.StopEndpoint(stopCtx, fresh.Email, fresh.Endpoint, tokProv.Token, store)
				sCancel()
				if sErr == nil {
					if after != nil {
						statuses[fresh.Email] = after
					}
					msg := fmt.Sprintf("Auto-stopped idle Colab VM %s (%s, idle %s >= %s)", fresh.Name, fresh.Accelerator, rep.IdleFor.Round(time.Second), autoStopIdle)
					fmt.Fprintf(os.Stderr, "[colab-guard] %s\n", msg)
					if once {
						notifier.NotifyInfoSync("agy-pro · Colab Auto-Stopped", msg)
					} else {
						notifier.NotifyInfo("agy-pro · Colab Auto-Stopped", msg)
					}
				}
			}
		}

		activeVMs := 0
		totalBurn := 0.0
		var burningAccts []string
		for _, e := range targets {
			st := statuses[e]
			if st == nil || st.CCU == nil {
				continue
			}
			if st.ActiveCount() > 0 || st.BurnRate() > 0.001 {
				activeVMs += st.ActiveCount()
				totalBurn += st.BurnRate()
				burningAccts = append(burningAccts, ui.DisplayEmail(e, true))
			}
		}
		if activeVMs > 0 || totalBurn > 0.001 {
			msg := fmt.Sprintf("%d active VM(s) burning %.2f CU/h (%s) — run `agy-pro colab stop --all`", activeVMs, totalBurn, strings.Join(burningAccts, ", "))
			fmt.Fprintf(os.Stderr, "[colab-guard] %s\n", msg)
			if once {
				notifier.NotifyInfoSync("agy-pro · Colab Burn Alert", msg)
			} else {
				notifier.NotifyInfo("agy-pro · Colab Burn Alert", msg)
			}
		}
	}

	checkOnce()
	if once {
		return 0
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return 0
		case <-ticker.C:
			checkOnce()
		}
	}
}

func fmtBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
