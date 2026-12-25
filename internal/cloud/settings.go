package cloud

import (
    "math"
    "regexp"
    "strings"
    "time"

    "github.com/elebirds/loaf/internal/fault"
)

// Settings is user-owned; projects cannot raise Safety's spending ceiling.
type Settings struct {
    DefaultAccount  string             `toml:"default_account,omitempty"`
    CredentialStore string             `toml:"credential_store,omitempty"`
    Defaults        Profile            `toml:"defaults,omitzero"`
    Safety          Ceiling            `toml:"safety,omitempty"`
    Accounts        map[string]Account `toml:"accounts,omitempty"`
}

// Ceiling is independent of convenience defaults and applies last.
type Ceiling struct {
    MaxComputeHourlyPrice string   `toml:"max_compute_hourly_price,omitempty"`
    Currency              string   `toml:"currency,omitempty"`
    MinCCUBalance         *float64 `toml:"min_ccu_balance,omitempty"`
}

// PoolTier is one ordered GPU/price tier in a priority acquisition pool.
type PoolTier struct {
    GPUModel              string `json:"gpu_model"`
    MaxComputeHourlyPrice *Money `json:"max_compute_hourly_price,omitempty"`
}

// Profile stores optional per-field overrides; nil and explicit zero differ.
type Profile struct {
    MaxStorageDailyPrice  *string       `toml:"max_storage_daily_price,omitempty"`
    Product               *string       `toml:"product,omitempty"`
    GPUVendor             *string       `toml:"gpu_vendor,omitempty"`
    GPUModels             []string      `toml:"gpu_models,omitzero"`
    Pool                  []string      `toml:"pool,omitzero"`
    GPUCount              *int          `toml:"gpu_count,omitempty"`
    MinGPUMemoryGiB       *int          `toml:"min_gpu_memory_gib,omitempty"`
    MinCPUs               *int          `toml:"min_cpus,omitempty"`
    MinMemoryGiB          *int          `toml:"min_memory_gib,omitempty"`
    MinDiskGiB            *int          `toml:"min_disk_gib,omitempty"`
    Regions               []string      `toml:"regions,omitzero"`
    MaxComputeHourlyPrice *string       `toml:"max_compute_hourly_price,omitempty"`
    WaitTimeout           *string       `toml:"wait_timeout,omitempty"`
    PollInterval          *string       `toml:"poll_interval,omitempty"`
    AutoDL                AutoDLProfile `toml:"autodl,omitempty"`
    Colab                 ColabProfile  `toml:"colab,omitempty"`
}

// ColabProfile keeps explicit Google Colab runtime preferences in profiles.
type ColabProfile struct {
    Variant       *string  `toml:"variant,omitempty"`
    HighMem       *bool    `toml:"high_mem,omitempty"`
    MinCCUBalance *float64 `toml:"min_ccu_balance,omitempty"`
}

// ColabOptions are frozen Colab runtime preferences in a Plan.
type ColabOptions struct {
    Variant       string   `json:"variant,omitempty"`
    HighMem       bool     `json:"high_mem,omitempty"`
    MinCCUBalance *float64 `json:"min_ccu_balance,omitempty"`
}

// AutoDLProfile keeps actual platform image inputs explicit, without a DSL.
type AutoDLProfile struct {
    Image              *string `toml:"image,omitempty"`
    PrivateImageUUID   *string `toml:"private_image_uuid,omitempty"`
    GPUSpecID          *int    `toml:"gpu_spec_id,omitempty"`
    GPUSpecUUID        *string `toml:"gpu_spec_uuid,omitempty"`
    CUDAFrom           *int    `toml:"cuda_from,omitempty"`
    ExpandSystemDiskGB *int    `toml:"expand_system_disk_gb,omitempty"`
    ExpandDataDiskGB   *int    `toml:"expand_data_disk_gb,omitempty"`
}

// Requirements are hard filters, not preferences that can be silently relaxed.
type Requirements struct {
    MaxStorageDailyPrice  *Money     `json:"max_storage_daily_price,omitempty"`
    GPUVendor             string     `json:"gpu_vendor,omitempty"`
    GPUModels             []string   `json:"gpu_models,omitempty"`
    Pool                  []PoolTier `json:"pool,omitempty"`
    GPUCount              int        `json:"gpu_count"`
    MinGPUMemoryGiB       int        `json:"min_gpu_memory_gib"`
    MinCPUs               int        `json:"min_cpus"`
    MinMemoryGiB          int        `json:"min_memory_gib"`
    MinDiskGiB            int        `json:"min_disk_gib"`
    Regions               []string   `json:"regions,omitempty"`
    MaxComputeHourlyPrice *Money     `json:"max_compute_hourly_price,omitempty"`
}

// ImageOptions are data, not a platform startup command for running training.
type ImageOptions struct {
    Name               string              `json:"name,omitempty"`
    Compatibility      *ImageCompatibility `json:"compatibility,omitempty"`
    Image              string              `json:"image,omitempty"`
    PrivateImageUUID   string              `json:"private_image_uuid,omitempty"`
    GPUSpecID          int                 `json:"gpu_spec_id,omitempty"`
    GPUSpecUUID        string              `json:"gpu_spec_uuid,omitempty"`
    CUDAFrom           int                 `json:"cuda_from,omitempty"`
    ExpandSystemDiskGB int                 `json:"expand_system_disk_gb"`
    ExpandDataDiskGB   int                 `json:"expand_data_disk_gb"`
}

// ImageCompatibility comes from a selected catalog entry, not a guessed UUID.
type ImageCompatibility struct {
    Vendor       string `json:"gpu_vendor,omitempty"`
    Architecture string `json:"architecture,omitempty"`
    CUDA         string `json:"cuda,omitempty"`
}

// Plan is frozen before monitoring or authorizing a purchase.
type Plan struct {
    // InventoryOffset is an ephemeral candidate location, not durable intent.
    DataDiskGB      int           `json:"data_disk_gb,omitempty"`
    Shutdown        *ShutdownPlan `json:"shutdown,omitempty"`
    InventoryOffset int           `json:"-"`
    QuoteLimit      int           `json:"-"` // Quote budget for a single search; zero uses the default.
    OfferID         string        `json:"offer_id,omitempty"`
    Product         string        `json:"product"`
    Requirements    Requirements  `json:"requirements"`
    AutoDL          ImageOptions  `json:"autodl"`
    Colab           ColabOptions  `json:"colab,omitempty"`
    WaitTimeout     string        `json:"wait_timeout"`
    PollInterval    string        `json:"poll_interval"`
    Clone           *CloneSource  `json:"clone,omitempty"`
}

// ParsePool parses ordered priority tiers such as "RTX 4090<=2.6" or "RTX 4090D".
func ParsePool(entries []string) ([]PoolTier, error) {
    if len(entries) == 0 {
        return nil, nil
    }
    if len(entries) > 64 {
        return nil, invalid()
    }
    tiers := make([]PoolTier, 0, len(entries))
    for _, raw := range entries {
        if raw == "" || strings.ContainsAny(raw, "\x00\r\n") {
            return nil, invalid()
        }
        entry := strings.TrimSpace(raw)
        if entry == "" {
            return nil, invalid()
        }
        if model, price, hasCap := strings.Cut(entry, "<="); hasCap {
            model = strings.TrimSpace(model)
            price = strings.TrimSpace(price)
            if model == "" || price == "" || strings.Contains(price, "<=") {
                return nil, invalid()
            }
            m, err := ParseMoney(price, "CNY")
            if err != nil {
                return nil, err
            }
            tiers = append(tiers, PoolTier{GPUModel: model, MaxComputeHourlyPrice: &m})
        } else {
            tiers = append(tiers, PoolTier{GPUModel: entry})
        }
    }
    return tiers, nil
}

func validatePoolTiers(tiers []PoolTier) error {
    if len(tiers) > 64 {
        return invalid()
    }
    for _, tier := range tiers {
        if strings.TrimSpace(tier.GPUModel) == "" || strings.ContainsAny(tier.GPUModel, "\x00\r\n") {
            return invalid()
        }
        if tier.MaxComputeHourlyPrice != nil {
            if _, err := ParseMoney(tier.MaxComputeHourlyPrice.Amount, tier.MaxComputeHourlyPrice.Currency); err != nil {
                return err
            }
        }
    }
    return nil
}

// QueryGPUModels returns the ordered unique GPU model names to request from provider search.
func (p Plan) QueryGPUModels() []string {
    if len(p.Requirements.GPUModels) > 0 {
        return append([]string{}, p.Requirements.GPUModels...)
    }
    tiers := p.Requirements.Pool
    if len(tiers) == 0 {
        return nil
    }
    seen := make(map[string]struct{}, len(tiers))
    models := make([]string, 0, len(tiers))
    for _, tier := range tiers {
        if _, ok := seen[tier.GPUModel]; ok {
            continue
        }
        seen[tier.GPUModel] = struct{}{}
        models = append(models, tier.GPUModel)
    }
    return models
}

// HasComputeBudget reports whether every eligible match is bounded by an hourly compute cap.
func (p Plan) HasComputeBudget() bool {
    if p.Requirements.MaxComputeHourlyPrice != nil {
        return true
    }
    tiers := p.Requirements.Pool
    if len(tiers) == 0 {
        return false
    }
    for _, tier := range tiers {
        if tier.MaxComputeHourlyPrice == nil {
            return false
        }
    }
    return true
}

func invalid() error { return fault.New("BAD_CONFIG", "cloud_config", nil) }

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var platformID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
var quotaProjectID = regexp.MustCompile(`^[a-z][a-z0-9.:-]{3,62}$`)

// ValidProvider reports whether provider is implemented.
func ValidProvider(provider string) bool { return provider == "autodl" || provider == "colab" }

// ValidProductFor reports whether product belongs to provider.
func ValidProductFor(provider, product string) bool {
    switch provider {
    case "autodl":
        return product == "standard" || product == "pro"
    case "colab":
        return product == "api" || product == "tun"
    default:
        return false
    }
}

// ProviderForProduct returns the owning provider for a valid product name.
func ProviderForProduct(product string) string {
    if ValidProductFor("autodl", product) {
        return "autodl"
    }
    if ValidProductFor("colab", product) {
        return "colab"
    }
    return ""
}

// ValidProduct reports whether product belongs to any implemented provider.
func ValidProduct(product string) bool { return ProviderForProduct(product) != "" }

// ValidColabVariant reports whether a Colab hardware variant is supported.
func ValidColabVariant(variant string) bool {
    switch strings.ToLower(variant) {
    case "", "gpu", "tpu", "cpu":
        return true
    default:
        return false
    }
}

// ValidCredentialStore limits selection to the two shipped storage methods.
func ValidCredentialStore(store string) bool { return store == "keyring" || store == "file" }

// Validate keeps authentication mode, principal and secret location separate.
func (r CredentialRef) Validate() error {
    switch r.Mode {
    case "session", "developer":
        if (r.Env == "") == (r.Key == "") {
            return invalid()
        }
        if r.Env != "" && !envName.MatchString(r.Env) || r.Key != "" && !platformID.MatchString(r.Key) {
            return invalid()
        }
        if r.Env != "" && r.Store != "" || r.Key != "" && !ValidCredentialStore(r.Store) {
            return invalid()
        }
        identity := r.Identity
        if identity != (Identity{}) {
            if identity.Kind != "main" && identity.Kind != "sub" || !platformID.MatchString(identity.ID) || identity.Username == "" || len(identity.Username) > 512 || strings.ContainsAny(identity.Username, "\x00\r\n") {
                return invalid()
            }
        }
        if r.Mode == "developer" && identity != (Identity{}) || r.Key != "" && (r.Mode != "session" || identity == (Identity{})) {
            return invalid()
        }
        return nil
    case "oauth2":
        if r.Env != "" || r.Key == "" || !platformID.MatchString(r.Key) || !ValidCredentialStore(r.Store) {
            return invalid()
        }
        identity := r.Identity
        if identity.Kind != "google" || !platformID.MatchString(identity.ID) || identity.Username == "" || len(identity.Username) > 512 || strings.ContainsAny(identity.Username, "\x00\r\n") {
            return invalid()
        }
        return nil
    case "adc":
        if r.Env != "" || r.Key != "" || r.Store != "" || r.Identity != (Identity{}) {
            return invalid()
        }
        return nil
    default:
        return invalid()
    }
}

// Validate rejects unrecognized credential declarations.
func (a Account) Validate() error {
    if !ValidProvider(a.Provider) || !ValidProductFor(a.Provider, a.DefaultProduct) || a.Credential.Validate() != nil || strings.ContainsAny(a.AppVersion, "\r\n\x00") || strings.ContainsAny(a.QuotaProject, "\r\n\x00") {
        return invalid()
    }
    switch a.Provider {
    case "autodl":
        if a.Credential.Mode != "session" && a.Credential.Mode != "developer" || a.QuotaProject != "" {
            return invalid()
        }
    case "colab":
        if a.Credential.Mode != "oauth2" && a.Credential.Mode != "adc" || a.AppVersion != "" {
            return invalid()
        }
        if a.QuotaProject != "" && !quotaProjectID.MatchString(a.QuotaProject) {
            return invalid()
        }
    }
    return nil
}

func validCCU(v float64) bool {
    return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 1e9
}

// WaitForever is the only public spelling for a stock wait without a deadline.
// Negative durations are rejected before conversion to the internal sentinel.
const WaitForever = "forever"
const UntilCanceled time.Duration = -1

func ParseStockWait(value string) (time.Duration, error) {
    if value == WaitForever {
        return UntilCanceled, nil
    }
    d, err := time.ParseDuration(value)
    if err != nil || d < 0 || d > 24*time.Hour {
        return 0, invalid()
    }
    return d, nil
}

// Resolve overlays each scalar independently and replaces entire allowlists.
func Resolve(safety Ceiling, layers ...Profile) (Plan, error) {
    r := Requirements{GPUCount: 1}
    p := Plan{WaitTimeout: "0s", PollInterval: "2s"}
    pollExplicit := false
    price := ""
    var rawPool []string
    for _, v := range layers {
        if len(v.GPUModels) > 0 && len(v.Pool) > 0 {
            return p, invalid()
        }
        if v.MaxStorageDailyPrice != nil {
            if *v.MaxStorageDailyPrice == "" {
                r.MaxStorageDailyPrice = nil
            } else {
                m, err := ParseMoney(*v.MaxStorageDailyPrice, "CNY")
                if err != nil {
                    return p, err
                }
                r.MaxStorageDailyPrice = &m
            }
        }
        if v.Product != nil {
            if !ValidProduct(*v.Product) {
                return p, invalid()
            }
            p.Product = *v.Product
        }
        if v.GPUVendor != nil {
            r.GPUVendor = strings.ToLower(*v.GPUVendor)
        }
        if v.GPUModels != nil {
            r.GPUModels = append([]string{}, v.GPUModels...)
            if len(v.GPUModels) > 0 {
                rawPool = nil
            }
        }
        if v.Pool != nil {
            rawPool = append([]string{}, v.Pool...)
            if len(v.Pool) > 0 {
                r.GPUModels = nil
            }
        }
        if v.Regions != nil {
            r.Regions = append([]string{}, v.Regions...)
        }
        if v.GPUCount != nil {
            r.GPUCount = *v.GPUCount
        }
        if v.MinGPUMemoryGiB != nil {
            r.MinGPUMemoryGiB = *v.MinGPUMemoryGiB
        }
        if v.MinCPUs != nil {
            r.MinCPUs = *v.MinCPUs
        }
        if v.MinMemoryGiB != nil {
            r.MinMemoryGiB = *v.MinMemoryGiB
        }
        if v.MinDiskGiB != nil {
            r.MinDiskGiB = *v.MinDiskGiB
        }
        if v.MaxComputeHourlyPrice != nil {
            price = *v.MaxComputeHourlyPrice
        }
        if v.WaitTimeout != nil {
            p.WaitTimeout = *v.WaitTimeout
        }
        if v.PollInterval != nil {
            p.PollInterval = *v.PollInterval
            pollExplicit = true
        }
        if v.Colab.Variant != nil {
            if !ValidColabVariant(*v.Colab.Variant) {
                return p, invalid()
            }
            p.Colab.Variant = strings.ToLower(*v.Colab.Variant)
        }
        if v.Colab.HighMem != nil {
            p.Colab.HighMem = *v.Colab.HighMem
        }
        if v.Colab.MinCCUBalance != nil {
            if !validCCU(*v.Colab.MinCCUBalance) {
                return p, invalid()
            }
            val := *v.Colab.MinCCUBalance
            p.Colab.MinCCUBalance = &val
        }
        if v.AutoDL.Image != nil {
            p.AutoDL.Image = *v.AutoDL.Image
        }
        if v.AutoDL.PrivateImageUUID != nil {
            p.AutoDL.PrivateImageUUID = *v.AutoDL.PrivateImageUUID
        }
        if v.AutoDL.GPUSpecID != nil {
            p.AutoDL.GPUSpecID = *v.AutoDL.GPUSpecID
        }
        if v.AutoDL.GPUSpecUUID != nil {
            p.AutoDL.GPUSpecUUID = *v.AutoDL.GPUSpecUUID
        }
        if v.AutoDL.CUDAFrom != nil {
            p.AutoDL.CUDAFrom = *v.AutoDL.CUDAFrom
        }
        if v.AutoDL.ExpandSystemDiskGB != nil {
            p.AutoDL.ExpandSystemDiskGB = *v.AutoDL.ExpandSystemDiskGB
        }
        if v.AutoDL.ExpandDataDiskGB != nil {
            p.AutoDL.ExpandDataDiskGB = *v.AutoDL.ExpandDataDiskGB
        }
    }
    if r.GPUCount < 1 || r.GPUCount > 64 || r.MinGPUMemoryGiB < 0 || r.MinCPUs < 0 || r.MinMemoryGiB < 0 || r.MinDiskGiB < 0 {
        return p, invalid()
    }
    if p.AutoDL.ExpandSystemDiskGB < 0 || p.AutoDL.ExpandSystemDiskGB > 500 || p.AutoDL.ExpandDataDiskGB < 0 || int64(p.AutoDL.ExpandDataDiskGB) > math.MaxInt64>>30 || p.AutoDL.CUDAFrom < 0 || p.AutoDL.GPUSpecID < 0 {
        return p, invalid()
    }
    for _, list := range [][]string{r.GPUModels, r.Regions} {
        if len(list) > 64 {
            return p, invalid()
        }
        for _, s := range list {
            if s == "" || strings.ContainsAny(s, "\x00\r\n") {
                return p, invalid()
            }
        }
    }
    if len(rawPool) > 0 {
        tiers, err := ParsePool(rawPool)
        if err != nil {
            return p, err
        }
        r.Pool = tiers
    }
    if price != "" {
        m, err := ParseMoney(price, "CNY")
        if err != nil {
            return p, err
        }
        r.MaxComputeHourlyPrice = &m
    }
    if safety.MinCCUBalance != nil {
        if !validCCU(*safety.MinCCUBalance) {
            return p, invalid()
        }
        if p.Colab.MinCCUBalance == nil || *safety.MinCCUBalance > *p.Colab.MinCCUBalance {
            floor := *safety.MinCCUBalance
            p.Colab.MinCCUBalance = &floor
        }
    }
    if safety.MaxComputeHourlyPrice != "" {
        if safety.Currency != "CNY" {
            return p, invalid()
        }
        m, err := ParseMoney(safety.MaxComputeHourlyPrice, safety.Currency)
        if err != nil {
            return p, err
        }
        if ProviderForProduct(p.Product) != "colab" {
            if r.MaxComputeHourlyPrice == nil || Less(m, *r.MaxComputeHourlyPrice) {
                r.MaxComputeHourlyPrice = &m
            }
            for i := range r.Pool {
                if r.Pool[i].MaxComputeHourlyPrice == nil || Less(m, *r.Pool[i].MaxComputeHourlyPrice) {
                    capped := m
                    r.Pool[i].MaxComputeHourlyPrice = &capped
                }
            }
        }
    } else if safety.Currency != "" {
        return p, invalid()
    }
    if ProviderForProduct(p.Product) == "colab" && !pollExplicit {
        p.PollInterval = "60s"
    }
    if _, err := ParseStockWait(p.WaitTimeout); err != nil {
        return p, fault.Invalid("--wait", "invalid_value", "cloud_stock_wait_invalid")
    }
    poll, err := time.ParseDuration(p.PollInterval)
    if err != nil || poll < time.Second || poll > 10*time.Minute {
        return p, invalid()
    }
    if ProviderForProduct(p.Product) == "colab" && poll < 30*time.Second {
        return p, fault.Invalid("--poll-interval", "invalid_value", "cloud_colab_poll_interval")
    }
    p.Requirements = r
    return p, nil
}
