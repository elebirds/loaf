package cloud

import (
    "strings"
    "time"

    "github.com/elebirds/loaf/internal/fault"
)

// ValidateAcquisition checks locally decidable creation conditions before consent.
// Live stock, price and clone source checks remain with their owning adapters.
func ValidateAcquisition(p Plan, mode string) error {
    switch ProviderForProduct(p.Product) {
    case "colab":
        return validateColabAcquisition(p, mode)
    case "autodl":
        if mode != "session" && mode != "developer" {
            return invalid()
        }
        if mode == "developer" && p.Product == "standard" {
            return Failure(&APIError{Code: "UNSUPPORTED_AUTH_PRODUCT"})
        }
        if err := validateAcquisitionPlan(p, mode, p.Clone == nil); err != nil {
            return err
        }
        if p.Clone != nil {
            return validateClone(p, p.Clone.Instance.Account)
        }
        return validateCreate(p, mode)
    default:
        return invalid()
    }
}

func validateColabAcquisition(p Plan, mode string) error {
    if mode != "oauth2" && mode != "adc" {
        return invalid()
    }
    if p.Clone != nil || p.OfferID != "" || p.DataDiskGB != 0 || p.Shutdown != nil {
        return Failure(&APIError{Code: "UNSUPPORTED_CAPABILITY"})
    }
    if p.AutoDL != (ImageOptions{}) {
        return Failure(&APIError{Code: "UNSUPPORTED_CAPABILITY"})
    }
    r := p.Requirements
    if len(r.Regions) > 0 || r.GPUVendor != "" || r.GPUCount != 1 || r.MinGPUMemoryGiB > 0 || r.MinCPUs > 0 || r.MinMemoryGiB > 0 || r.MinDiskGiB > 0 || r.MaxComputeHourlyPrice != nil || r.MaxStorageDailyPrice != nil {
        return Failure(&APIError{Code: "UNSUPPORTED_CAPABILITY"})
    }
    if !ValidColabVariant(p.Colab.Variant) {
        return invalid()
    }
    if p.Colab.MinCCUBalance != nil && !validCCU(*p.Colab.MinCCUBalance) {
        return invalid()
    }
    if err := validatePoolTiers(r.Pool); err != nil {
        return err
    }
    for _, tier := range r.Pool {
        if tier.MaxComputeHourlyPrice != nil {
            return Failure(&APIError{Code: "UNSUPPORTED_CAPABILITY"})
        }
    }
    poll, err := time.ParseDuration(p.PollInterval)
    if err != nil || poll < 30*time.Second || poll > 10*time.Minute {
        return fault.Invalid("--poll-interval", "invalid_value", "cloud_colab_poll_interval")
    }
    if p.Colab.Variant == "cpu" {
        if len(r.GPUModels) > 0 || len(r.Pool) > 0 {
            return fault.Invalid("--colab-variant", "conflicting_arguments", "cloud_colab_cpu_conflict")
        }
        return nil
    }
    if len(r.GPUModels) == 0 && len(r.Pool) == 0 {
        return fault.Invalid("--gpu-model", "missing_argument", "cloud_colab_accelerator_required")
    }
    return nil
}

// ValidateAcquisitionWindow checks selection and budget conditions even when a
// clone's live source metadata has not been obtained yet.
func ValidateAcquisitionWindow(p Plan) error {
    return validateAcquisitionPlan(p, "", false)
}

func validateAcquisitionPlan(p Plan, mode string, ordinaryCreate bool) error {
    if err := p.Shutdown.Validate(p.Product, false); err != nil {
        return err
    }
    if p.DataDiskGB < 0 || int64(p.DataDiskGB) > 1<<33-1 || p.DataDiskGB > 0 && p.Product != "standard" {
        return fault.Invalid("--data-disk", "invalid_value", "cloud_disk_size")
    }
    if !ValidProduct(p.Product) || len(p.OfferID) > 512 || strings.ContainsAny(p.OfferID, "\x00\r\n\t") {
        return invalid()
    }
    if err := validatePoolTiers(p.Requirements.Pool); err != nil {
        return err
    }
    var failure *fault.Error
    add := func(argument, reason, message string) {
        if failure == nil {
            failure = fault.Invalid(argument, reason, message)
        }
        failure.Issues = append(failure.Issues, fault.Issue{Argument: argument, Reason: reason})
    }
    if p.OfferID != "" && p.WaitTimeout != "0s" {
        add("--offer", "conflicting_arguments", "cloud_offer_wait")
    }
    if (p.WaitTimeout == WaitForever || p.OfferID != "") && !p.HasComputeBudget() {
        add("--max-compute-hourly-price", "missing_argument", "cloud_budget_required")
    }
    if (p.WaitTimeout == WaitForever || p.OfferID != "") && (p.DataDiskGB > 0 || p.AutoDL.ExpandDataDiskGB > 0 || p.AutoDL.ExpandSystemDiskGB > 0) && p.Requirements.MaxStorageDailyPrice == nil {
        add("--max-storage-daily-price", "missing_argument", "cloud_storage_budget_required")
    }
    if ordinaryCreate {
        if p.AutoDL.Image == "" && p.AutoDL.PrivateImageUUID == "" {
            add("--image", "missing_argument", "cloud_image_required")
        } else if p.AutoDL.Image != "" && p.AutoDL.PrivateImageUUID != "" {
            add("--image", "conflicting_arguments", "cloud_image_conflict")
        }
        if p.Product == "pro" && p.AutoDL.CUDAFrom <= 0 {
            add("--cuda-from", "missing_argument", "cloud_cuda_required")
        }
        if p.Product == "pro" && mode == "developer" && p.AutoDL.GPUSpecUUID == "" {
            add("--gpu-spec", "missing_argument", "cloud_spec_required")
        }
    }
    if failure != nil {
        return failure
    }
    return nil
}
