package colab

import (
	"fmt"
	"strings"
	"time"
)

const (
	DefaultColabDomain = "https://colab.research.google.com"
	TunnelPrefix       = "/tun/m"
	ClientAgentValue   = "colab-cli"
	XSSIPrefix         = ")]}'"

	CUExpiryDays           = 90
	GrantDetectThresholdCU = 50.0
	DefaultMonthlyGrantCU  = 200.0
)

// Variant matches Google Colab's /tun/m/assign variant query parameter.
type Variant string

const (
	VariantDefault Variant = "DEFAULT"
	VariantGPU     Variant = "GPU"
	VariantTPU     Variant = "TPU"
)

// Shape matches Google Colab's machine shape enum.
type Shape int

const (
	ShapeStandard Shape = 0
	ShapeHighRAM  Shape = 1
)

func (s Shape) DisplayLabel() string {
	if s == ShapeHighRAM {
		return "High-RAM"
	}
	return "Standard"
}

// HardwareSpec describes a Colab accelerator tier and its reference CU/hr burn rate.
type HardwareSpec struct {
	Name            string
	Category        string // cpu, gpu, tpu
	Variant         Variant
	Accelerator     string // NONE, T4, L4, A100, G4, H100, V5E1, V6E1
	VRAM            string
	RAMStandard     string
	RAMHighMem      string
	SupportsHighMem bool
	RateStandard    float64
	RateHighMem     float64
	Note            string
}

// HardwareCatalog lists known Colab machine types ordered by approximate tier/cost.
var HardwareCatalog = []HardwareSpec{
	{
		Name: "CPU", Category: "cpu", Variant: VariantDefault, Accelerator: "NONE",
		VRAM: "-", RAMStandard: "~12.7 GB", RAMHighMem: "~51 GB",
		SupportsHighMem: true, RateStandard: 0.07, RateHighMem: 0.14,
		Note: "Lightweight scripts & setup",
	},
	{
		Name: "T4", Category: "gpu", Variant: VariantGPU, Accelerator: "T4",
		VRAM: "15 GB", RAMStandard: "~12.7 GB", RAMHighMem: "~51 GB",
		SupportsHighMem: true, RateStandard: 1.07, RateHighMem: 1.27,
		Note: "Entry GPU · inference & small models",
	},
	{
		Name: "L4", Category: "gpu", Variant: VariantGPU, Accelerator: "L4",
		VRAM: "22.5 GB", RAMStandard: "~53 GB", RAMHighMem: "~53 GB",
		SupportsHighMem: false, RateStandard: 1.54, RateHighMem: 1.54,
		Note: "High value GPU · fixed high-RAM",
	},
	{
		Name: "V5E1", Category: "tpu", Variant: VariantTPU, Accelerator: "V5E1",
		VRAM: "16 GB HBM", RAMStandard: "~47 GB", RAMHighMem: "~47 GB",
		SupportsHighMem: false, RateStandard: 2.92, RateHighMem: 2.92,
		Note: "TPU v5e-1 · JAX / PyTorch XLA",
	},
	{
		Name: "V6E1", Category: "tpu", Variant: VariantTPU, Accelerator: "V6E1",
		VRAM: "32 GB HBM", RAMStandard: "~170 GB", RAMHighMem: "~170 GB",
		SupportsHighMem: false, RateStandard: 4.08, RateHighMem: 4.08,
		Note: "TPU v6e-1 · high-bandwidth matrix",
	},
	{
		Name: "A100", Category: "gpu", Variant: VariantGPU, Accelerator: "A100",
		VRAM: "40 / 80 GB", RAMStandard: "~83.5 GB", RAMHighMem: "~167 GB",
		SupportsHighMem: true, RateStandard: 5.30, RateHighMem: 6.77,
		Note: "Flagship training & diffusion GPU",
	},
	{
		Name: "G4", Category: "gpu", Variant: VariantGPU, Accelerator: "G4",
		VRAM: "96 GB (RTX PRO 6000)", RAMStandard: "~176 GB", RAMHighMem: "~176 GB",
		SupportsHighMem: false, RateStandard: 8.90, RateHighMem: 8.90,
		Note: "Workstation Blackwell 96GB GPU",
	},
	{
		Name: "H100", Category: "gpu", Variant: VariantGPU, Accelerator: "H100",
		VRAM: "80 GB", RAMStandard: "~167 GB", RAMHighMem: "~167 GB",
		SupportsHighMem: false, RateStandard: 18.05, RateHighMem: 18.05,
		Note: "Large-scale training & inference",
	},
}

// LookupHardware returns the catalog entry for a hardware name (case-insensitive).
func LookupHardware(name string) (HardwareSpec, bool) {
	up := strings.ToUpper(strings.TrimSpace(name))
	if up == "" || up == "NONE" {
		up = "CPU"
	}
	for _, h := range HardwareCatalog {
		if h.Name == up || h.Accelerator == up {
			return h, true
		}
	}
	return HardwareSpec{}, false
}

// ResolveHardware maps user GPU/TPU/CPU choices into Colab API variant, accelerator, and shape.
// Matches google-colab-cli's HIGH_MEM_ONLY_ACCELERATORS rule (L4, V5E1, V6E1 force Standard shape).
func ResolveHardware(gpu, tpu string, highMem bool) (Variant, string, Shape, error) {
	g := strings.ToUpper(strings.TrimSpace(gpu))
	t := strings.ToUpper(strings.TrimSpace(tpu))
	if g != "" && t != "" {
		return "", "", ShapeStandard, fmt.Errorf("cannot specify both --gpu (%s) and --tpu (%s)", g, t)
	}
	target := "CPU"
	if g != "" {
		target = g
	} else if t != "" {
		target = t
	}
	spec, ok := LookupHardware(target)
	if !ok {
		return "", "", ShapeStandard, fmt.Errorf("unsupported accelerator %q (supported: CPU, T4, L4, A100, G4, H100, V5E1, V6E1)", target)
	}
	if g != "" && spec.Category != "gpu" && spec.Name != "CPU" {
		return "", "", ShapeStandard, fmt.Errorf("%q is not a GPU (use --tpu %s)", g, spec.Name)
	}
	if t != "" && spec.Category != "tpu" {
		return "", "", ShapeStandard, fmt.Errorf("%q is not a TPU (use --gpu %s)", t, spec.Name)
	}
	shape := ShapeStandard
	if highMem && spec.SupportsHighMem {
		shape = ShapeHighRAM
	}
	return spec.Variant, spec.Accelerator, shape, nil
}

// HardwareCandidate represents a resolved accelerator/shape tuple for allocation or fallback.
type HardwareCandidate struct {
	Variant     Variant
	Accelerator string
	Shape       Shape
}

func (h HardwareCandidate) Label() string {
	return HardwareLabel(h.Accelerator)
}

// ResolveHardwareList parses comma-separated GPU or TPU fallback chains (e.g. "G4,A100,L4").
// Deduplicates case-insensitively while preserving user priority order and validating every entry.
func ResolveHardwareList(gpu, tpu string, highMem bool) ([]HardwareCandidate, error) {
	gRaw := strings.TrimSpace(gpu)
	tRaw := strings.TrimSpace(tpu)
	if gRaw != "" && tRaw != "" {
		return nil, fmt.Errorf("cannot specify both --gpu (%s) and --tpu (%s)", gRaw, tRaw)
	}
	if gRaw == "" && tRaw == "" {
		v, acc, shape, err := ResolveHardware("", "", highMem)
		if err != nil {
			return nil, err
		}
		return []HardwareCandidate{{Variant: v, Accelerator: acc, Shape: shape}}, nil
	}

	isGPU := gRaw != ""
	raw := gRaw
	if !isGPU {
		raw = tRaw
	}
	parts := strings.Split(raw, ",")
	seen := make(map[string]bool, len(parts))
	out := make([]HardwareCandidate, 0, len(parts))
	for _, p := range parts {
		item := strings.TrimSpace(p)
		if item == "" {
			continue
		}
		var v Variant
		var acc string
		var shape Shape
		var err error
		if isGPU {
			v, acc, shape, err = ResolveHardware(item, "", highMem)
		} else {
			v, acc, shape, err = ResolveHardware("", item, highMem)
		}
		if err != nil {
			return nil, err
		}
		key := strings.ToUpper(acc)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, HardwareCandidate{Variant: v, Accelerator: acc, Shape: shape})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("empty accelerator specification %q", raw)
	}
	return out, nil
}

// HardwareLabel normalizes a Colab accelerator string ("NONE" -> "CPU").
func HardwareLabel(accel string) string {
	up := strings.ToUpper(strings.TrimSpace(accel))
	if up == "" || up == "NONE" {
		return "CPU"
	}
	return up
}

// EstimateHourlyRate returns the approximate CU/hr burn rate for an accelerator + shape.
func EstimateHourlyRate(accel string, highMem bool) float64 {
	spec, ok := LookupHardware(accel)
	if !ok {
		return 0
	}
	if highMem && spec.SupportsHighMem && spec.RateHighMem > 0 {
		return spec.RateHighMem
	}
	return spec.RateStandard
}

// CCUInfo mirrors GET /tun/m/ccu-info from Colab's tunnel backend.
type CCUInfo struct {
	CurrentBalance        float64  `json:"currentBalance"`
	ConsumptionRateHourly float64  `json:"consumptionRateHourly"`
	AssignmentsCount      int      `json:"assignmentsCount"`
	EligibleGPUs          []string `json:"eligibleGpus,omitempty"`
	IneligibleGPUs        []string `json:"ineligibleGpus,omitempty"`
	EligibleTPUs          []string `json:"eligibleTpus,omitempty"`
	IneligibleTPUs        []string `json:"ineligibleTpus,omitempty"`
}

// HasPremiumGPU reports whether the account has access beyond the free T4 tier.
func (c *CCUInfo) HasPremiumGPU() bool {
	if c == nil {
		return false
	}
	for _, g := range c.EligibleGPUs {
		switch strings.ToUpper(g) {
		case "L4", "A100", "G4", "H100":
			return true
		}
	}
	return false
}

// RuntimeProxyInfo holds the short-lived runtime proxy endpoint & token for a Colab VM.
type RuntimeProxyInfo struct {
	Token                 string    `json:"token"`
	TokenExpiresInSeconds int       `json:"tokenExpiresInSeconds"`
	URL                   string    `json:"url"`
	ExpiresAt             time.Time `json:"expires_at,omitempty"`
}

// Assignment represents a single allocated Colab VM from /tun/m/assignments or /tun/m/assign.
type Assignment struct {
	Accelerator  string           `json:"accelerator"`
	Endpoint     string           `json:"endpoint"`
	Variant      int              `json:"variant"`
	MachineShape Shape            `json:"machineShape"`
	Proxy        RuntimeProxyInfo `json:"runtimeProxyInfo"`
}

// VariantLabel formats the numeric AssignmentVariant enum from /tun/m/assignments.
func (a Assignment) VariantLabel() string {
	switch a.Variant {
	case 1:
		return "GPU"
	case 2:
		return "TPU"
	default:
		return "CPU"
	}
}

// SessionRecord persists an active Colab session locally under <StateDir>/colab/sessions.json.
type SessionRecord struct {
	Name           string    `json:"name"`
	Email          string    `json:"email"`
	Endpoint       string    `json:"endpoint"`
	URL            string    `json:"url"`
	Token          string    `json:"token"`
	TokenExpiresAt time.Time `json:"token_expires_at,omitempty"`
	Variant        string    `json:"variant"`
	Accelerator    string    `json:"accelerator"`
	Shape          string    `json:"shape"`
	KernelID       string    `json:"kernel_id,omitempty"`
	SessionID      string    `json:"session_id,omitempty"`
	CreatedAt      time.Time `json:"created_at,omitempty"`
}

// GrantBatch records one monthly CU credit grant for 90-day FIFO expiry estimation.
type GrantBatch struct {
	Date      string  `json:"date"`                 // YYYY-MM-DD
	Amount    float64 `json:"amount"`               // CU credited
	ExpiresAt string  `json:"expires_at,omitempty"` // YYYY-MM-DD (default Date + 90d)
	Source    string  `json:"source,omitempty"`     // "auto" or "manual"
}

// AccountBilling stores per-account renewal metadata and last-seen CCU snapshot.
type AccountBilling struct {
	BillingDay        int          `json:"billing_day,omitempty"`         // 1..31
	BillingDaySource  string       `json:"billing_day_source,omitempty"`  // "auto" or "manual"
	MonthlyGrantUnits float64      `json:"monthly_grant_units,omitempty"` // default 200
	LastSeenBalance   *float64     `json:"last_seen_balance,omitempty"`
	LastGrantAt       string       `json:"last_grant_at,omitempty"`
	LastGrantDelta    float64      `json:"last_grant_delta,omitempty"`
	GrantBatches      []GrantBatch `json:"grant_batches,omitempty"`
}

// ExpiryBatch summarizes a remaining CU batch with its expiry countdown.
type ExpiryBatch struct {
	GrantedAt       string  `json:"granted_at"`
	ExpiresAt       string  `json:"expires_at"`
	DaysUntilExpiry int     `json:"days_until_expiry"`
	RemainingUnits  float64 `json:"remaining_units"`
	Source          string  `json:"source"`
}

// ExpiryInfo summarizes the soonest-expiring CU batch for an account.
type ExpiryInfo struct {
	Units           float64       `json:"units"`
	GrantedAt       string        `json:"granted_at"`
	ExpiresAt       string        `json:"expires_at"`
	DaysUntilExpiry int           `json:"days_until_expiry"`
	Source          string        `json:"source"`
	Batches         []ExpiryBatch `json:"batches,omitempty"`
}

// RenewalInfo summarizes the next expected monthly grant date.
type RenewalInfo struct {
	BillingDay        int     `json:"billing_day,omitempty"`
	MonthlyGrantUnits float64 `json:"monthly_grant_units"`
	NextRenewalDate   string  `json:"next_renewal_date,omitempty"`
	DaysUntilRenewal  int     `json:"days_until_renewal,omitempty"`
}

// AccountStatus aggregates live CCU, active VMs, and expiry metadata for one account.
type AccountStatus struct {
	Email       string       `json:"email"`
	CCU         *CCUInfo     `json:"ccu,omitempty"`
	Assignments []Assignment `json:"assignments,omitempty"`
	FetchedAt   float64      `json:"fetched_at"`
	Error       string       `json:"error,omitempty"`
	Expiry      *ExpiryInfo  `json:"expiry,omitempty"`
	Renewal     *RenewalInfo `json:"renewal,omitempty"`
}

// ActiveCount returns the authoritative count of active VMs on this account.
func (s *AccountStatus) ActiveCount() int {
	if s == nil {
		return 0
	}
	n := len(s.Assignments)
	if s.CCU != nil && s.CCU.AssignmentsCount > n {
		n = s.CCU.AssignmentsCount
	}
	return n
}

// BurnRate returns the current hourly CU burn rate.
func (s *AccountStatus) BurnRate() float64 {
	if s == nil || s.CCU == nil {
		return 0
	}
	return s.CCU.ConsumptionRateHourly
}

// HardwareProbe contains live telemetry queried from a running Colab VM.
type HardwareProbe struct {
	GPUName      string  `json:"gpu_name,omitempty"`
	VRAMUsedMB   float64 `json:"vram_used_mb,omitempty"`
	VRAMTotalMB  float64 `json:"vram_total_mb,omitempty"`
	GPUUtilPct   float64 `json:"gpu_util_pct,omitempty"`
	GPUTempC     float64 `json:"gpu_temp_c,omitempty"`
	RAMUsedGB    float64 `json:"ram_used_gb,omitempty"`
	RAMTotalGB   float64 `json:"ram_total_gb,omitempty"`
	CPUCount     int     `json:"cpu_count,omitempty"`
	DiskFreeGB   float64 `json:"disk_free_gb,omitempty"`
	DiskTotalGB  float64 `json:"disk_total_gb,omitempty"`
	PythonVer    string  `json:"python_ver,omitempty"`
	TorchVer     string  `json:"torch_ver,omitempty"`
	CUDAVer      string  `json:"cuda_ver,omitempty"`
}

// RemoteEntry describes a file or directory returned by Jupyter Contents API.
type RemoteEntry struct {
	Name         string `json:"name"`
	Path         string `json:"path"`
	Type         string `json:"type"` // "file", "directory", "notebook"
	Size         int64  `json:"size"`
	LastModified string `json:"last_modified,omitempty"`
	MimeType     string `json:"mimetype,omitempty"`
}
