package cli

import (
    "encoding/base64"
    "encoding/csv"
    "strconv"
    "strings"
    "time"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/cloud"
)

func cloudPoolStrings(tiers []cloud.PoolTier) []string {
    out := make([]string, 0, len(tiers))
    for _, tier := range tiers {
        if tier.MaxComputeHourlyPrice != nil {
            out = append(out, tier.GPUModel+"<="+tier.MaxComputeHourlyPrice.Amount)
        } else {
            out = append(out, tier.GPUModel)
        }
    }
    return out
}

func cloudCSV(values []string) string {
    if len(values) == 0 {
        return ""
    }
    var b strings.Builder
    w := csv.NewWriter(&b)
    _ = w.Write(values)
    w.Flush()
    return strings.TrimSuffix(b.String(), "\n")
}

// cloudPlanCommand freezes public conditions from the local preview, without
// turning built-in defaults or pending clone inheritance into overrides.
func cloudPlanCommand(in client.CloudAcquireInput, p client.CloudPreview) []string {
    plan, r := p.Plan, p.Plan.Requirements
    e := in.Plan.Explicit
    args := []string{"loaf", "cloud", "acquire", p.Target}
    add := func(flag, value, builtin string, explicit bool) {
        if explicit || value != "" && value != builtin {
            args = append(args, flag+"="+value)
        }
    }
    // A named profile is not a prerequisite of the copied command. Its
    // default-valued overrides may still be needed to mask lower layers.
    explicit := func(key string, flagSet bool) bool {
        name, source := in.Plan.Profile, p.Sources[key]
        return flagSet || name != "" && (source == "user resources."+name || source == "project resources."+name)
    }
    add("--account", p.Account, "", false)
    add("--product", plan.Product, "", false)
    add("--pool", cloudCSV(cloudPoolStrings(r.Pool)), "", explicit("pool", e.Pool != nil))
    add("--gpu-model", cloudCSV(r.GPUModels), "", explicit("gpu_models", e.GPUModels != nil))
    add("--gpu-vendor", r.GPUVendor, "", explicit("gpu_vendor", e.GPUVendor != nil))
    if r.GPUCount > 0 {
        add("--gpu-count", strconv.Itoa(r.GPUCount), "1", explicit("gpu_count", e.GPUCount != nil))
    }
    for _, v := range []struct {
        flag, key string
        n         int
        set       bool
    }{
        {"--min-gpu-memory", "min_gpu_memory_gib", r.MinGPUMemoryGiB, e.MinGPUMemoryGiB != nil},
        {"--min-memory", "min_memory_gib", r.MinMemoryGiB, e.MinMemoryGiB != nil},
        {"--min-disk", "min_disk_gib", r.MinDiskGiB, e.MinDiskGiB != nil},
    } {
        add(v.flag, strconv.Itoa(v.n)+"GiB", "0GiB", explicit(v.key, v.set))
    }
    add("--min-cpus", strconv.Itoa(r.MinCPUs), "0", explicit("min_cpus", e.MinCPUs != nil))
    price, storage := "", ""
    if r.MaxComputeHourlyPrice != nil {
        price = r.MaxComputeHourlyPrice.Amount
    }
    if r.MaxStorageDailyPrice != nil {
        storage = r.MaxStorageDailyPrice.Amount
    }
    add("--max-compute-hourly-price", price, "", explicit("max_compute_hourly_price", e.MaxComputeHourlyPrice != nil))
    add("--max-storage-daily-price", storage, "", explicit("max_storage_daily_price", e.MaxStorageDailyPrice != nil))
    add("--currency", "CNY", "CNY", explicit("currency", e.Currency != nil))
    pollBuiltin := "2s"
    if cloud.ProviderForProduct(plan.Product) == "colab" {
        pollBuiltin = "60s"
    }
    add("--poll-interval", plan.PollInterval, pollBuiltin, explicit("poll_interval", e.PollInterval != nil))
    if plan.Colab.Variant != "" {
        add("--colab-variant", plan.Colab.Variant, "", explicit("colab.variant", e.Colab.Variant != nil))
    }
    if plan.Colab.HighMem {
        add("--colab-high-mem", "true", "false", explicit("colab.high_mem", e.Colab.HighMem != nil))
    }
    if plan.Colab.MinCCUBalance != nil {
        add("--min-ccu-balance", strconv.FormatFloat(*plan.Colab.MinCCUBalance, 'f', -1, 64), "", explicit("colab.min_ccu_balance", e.Colab.MinCCUBalance != nil))
    }
    waitDefault, readyDefault := "0s", 5*time.Minute
    if in.CloneFrom != nil {
        waitDefault, readyDefault = "30m", client.DefaultCloneReadyTimeout
    }
    if in.ReadyTimeoutExplicit || in.ReadyTimeout > 0 {
        add("--ready-timeout", in.ReadyTimeout.String(), readyDefault.String(), in.ReadyTimeoutExplicit)
    }
    if in.Limit > 0 {
        add("--limit", strconv.Itoa(in.Limit), "100", false)
    }
    add("--remote-dir", in.RemoteBase, client.DefaultRemoteBase, in.RemoteBaseExplicit)
    if in.OfferID != "" {
        add("--offer", encodeOfferSelection(in.OfferID, in.Plan.InventoryOffset), "", false)
    } else {
        add("--continuous", strconv.FormatBool(plan.Continuous), "false", explicit("continuous", e.Continuous != nil))
        if !plan.Continuous {
            add("--wait", plan.WaitTimeout, waitDefault, explicit("wait_timeout", e.WaitTimeout != nil))
        }
    }
    add("--region", cloudCSV(r.Regions), "", explicit("regions", e.Regions != nil))
    if plan.DataDiskGB > 0 {
        add("--data-disk", strconv.Itoa(plan.DataDiskGB)+"GB", "", true)
    } else {
        add("--expand-data-disk", strconv.Itoa(plan.AutoDL.ExpandDataDiskGB), "0", explicit("autodl.expand_data_disk_gb", e.AutoDL.ExpandDataDiskGB != nil))
    }
    if timer := plan.Shutdown; timer != nil {
        add("--shutdown-after", timer.After, "", false)
        if timer.At != nil {
            add("--shutdown-at", timer.At.Format(time.RFC3339), "", true)
        }
    }
    if in.CloneFrom != nil {
        add("--clone-from", *in.CloneFrom, "", true)
    } else {
        add("--image", plan.AutoDL.Image, "", explicit("autodl.image", e.AutoDL.Image != nil))
        add("--private-image", plan.AutoDL.PrivateImageUUID, "", explicit("autodl.private_image_uuid", e.AutoDL.PrivateImageUUID != nil))
        add("--expand-system-disk", strconv.Itoa(plan.AutoDL.ExpandSystemDiskGB), "0", explicit("autodl.expand_system_disk_gb", e.AutoDL.ExpandSystemDiskGB != nil))
        add("--cuda-from", strconv.Itoa(plan.AutoDL.CUDAFrom), "0", explicit("autodl.cuda_from", e.AutoDL.CUDAFrom != nil))
        add("--gpu-spec", plan.AutoDL.GPUSpecUUID, "", explicit("autodl.gpu_spec_uuid", e.AutoDL.GPUSpecUUID != nil))
        add("--gpu-spec-id", strconv.Itoa(plan.AutoDL.GPUSpecID), "0", explicit("autodl.gpu_spec_id", e.AutoDL.GPUSpecID != nil))
    }
    add("--allow-unquoted", strconv.FormatBool(in.AllowUnquoted), "false", false)
    add("--replace", strconv.FormatBool(in.Replace), "false", false)
    add("--release-source", strconv.FormatBool(in.ReleaseSource), "false", false)
    // Do not copy private URLs or fall back to a different configured webhook.
    if in.Webhook != nil {
        add("--webhook", "", "", true)
    }
    return args
}

// Paging hints are discovery locations, never authorization or reservations.
// Receipts keep the canonical ID; this hint only lives in copied CLI input.
func encodeOfferSelection(id string, offset int) string {
    if offset == 0 {
        return id
    }
    return "loaf-offer-v1:" + strconv.Itoa(offset) + ":" + base64.RawURLEncoding.EncodeToString([]byte(id))
}

func decodeOfferSelection(value string) (string, int, error) {
    if !strings.HasPrefix(value, "loaf-offer-v1:") {
        return value, 0, nil
    }
    parts := strings.Split(strings.TrimPrefix(value, "loaf-offer-v1:"), ":")
    if len(parts) != 2 {
        return "", 0, parseFailure()
    }
    offset, err := strconv.Atoi(parts[0])
    if err != nil || offset < 0 || offset > 1000000 {
        return "", 0, parseFailure()
    }
    data, err := base64.RawURLEncoding.DecodeString(parts[1])
    if err != nil || len(data) == 0 || len(data) > 512 {
        return "", 0, parseFailure()
    }
    return string(data), offset, nil
}
