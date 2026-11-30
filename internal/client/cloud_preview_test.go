package client

import (
    "context"
    "path/filepath"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
)

func TestClonePreviewResolvesFrozenSourceLocally(t *testing.T) {
    a := cloud.Account{Provider: "autodl", DefaultProduct: "standard", Credential: cloud.CredentialRef{Mode: "session", Env: "FIXTURE_TOKEN"}}
    b := cloud.Binding{Ref: cloud.Ref{Provider: "autodl", Product: "standard", Account: "removed", ID: "original"}, Settings: a}
    settings := config.Global{Targets: map[string]config.Target{"old": {Cloud: &b, RemoteBase: "~/projects"}}}
    r := Resources{Settings: settings, CWD: t.TempDir()}
    name := "old"
    input := CloudAcquireInput{Name: "copy", CloneFrom: &name, RemoteBase: "~/projects", Limit: 100, ReadyTimeout: time.Minute}
    got, err := r.CloudPreview(context.Background(), input)
    if err != nil || got.CloneSource == nil || *got.CloneSource != b.Ref || got.Account != "removed" || got.Plan.WaitTimeout != "30m" || len(got.Inherited) != 6 {
        t.Fatal(got, err)
    }
    image := "other-image"
    input.Plan.Explicit.AutoDL.Image = &image
    if _, err := r.CloudPreview(context.Background(), input); err == nil {
        t.Fatal("clone preview accepted conflicting image")
    }
}

func TestCatalogUnsupportedBeforeSecretAccess(t *testing.T) {
    a := cloud.Account{Provider: "autodl", DefaultProduct: "pro", Credential: cloud.CredentialRef{Mode: "developer", Env: "FIXTURE_TOKEN"}}
    r := Resources{Settings: config.Global{Cloud: cloud.Settings{DefaultAccount: "main", Accounts: map[string]cloud.Account{"main": a}}}, Cloud: &cloud.Service{Open: func(context.Context, string, cloud.Account, string) (cloud.Provider, error) {
        t.Fatal("opened unsupported directory credentials")
        return nil, nil
    }}}
    if _, err := r.CloudCatalog(context.Background(), CloudSelect{}, cloud.CatalogInput{Category: "image", Limit: 100}); err == nil {
        t.Fatal("developer directory invented")
    }
}

func TestPreviewRejectsExistingLocalAliasWithoutState(t *testing.T) {
    r := Resources{Config: config.New(filepath.Join(t.TempDir(), "home"), "", ""), Settings: config.Global{Targets: map[string]config.Target{"gpu": {Destination: "fixture"}}}, CWD: t.TempDir()}
    _, err := r.CloudPreview(context.Background(), CloudAcquireInput{Name: "gpu", RemoteBase: "~/projects", Limit: 100})
    if err == nil {
        t.Fatal("preview accepted occupied alias")
    }
}

func TestCloudAliasesFollowPrincipalNotConvenienceDefaults(t *testing.T) {
    a := cloud.Account{Provider: "autodl", DefaultProduct: "standard", Credential: cloud.CredentialRef{Mode: "session", Env: "FIRST_TOKEN"}}
    b := a
    b.DefaultProduct = "pro"
    b.AppVersion = "changed"
    if !sameCloudPrincipal(a, b) {
        t.Fatal("preference hid the alias")
    }
    b.Credential.Env = "OTHER_TOKEN"
    if sameCloudPrincipal(a, b) {
        t.Fatal("unverified replacement inherited alias")
    }
    a.Credential.Identity = cloud.Identity{Kind: "main", ID: "same-user", Username: "before"}
    b.Credential.Identity = cloud.Identity{Kind: "main", ID: "same-user", Username: "after"}
    if !sameCloudPrincipal(a, b) {
        t.Fatal("reauthentication hid the same principal")
    }
    b.Credential.Identity.ID = "different-user"
    if sameCloudPrincipal(a, b) {
        t.Fatal("different principal inherited alias")
    }
}

func TestClonePreviewPreservesProfileOverridesAndPoolSafetyProvenance(t *testing.T) {
    a := cloud.Account{Provider: "autodl", DefaultProduct: "standard", Credential: cloud.CredentialRef{Mode: "session", Env: "FIXTURE_TOKEN"}}
    b := cloud.Binding{Ref: cloud.Ref{Provider: "autodl", Product: "standard", Account: "main", ID: "original"}, Settings: a}
    count, disk := 4, 120
    settings := config.Global{
        Targets: map[string]config.Target{"old": {Cloud: &b, RemoteBase: "~/projects"}},
        Cloud: cloud.Settings{
            DefaultAccount: "main",
            Accounts:       map[string]cloud.Account{"main": a},
            Safety:         cloud.Ceiling{MaxComputeHourlyPrice: "2.40", Currency: "CNY"},
        },
        Resources: map[string]cloud.Profile{
            "train": {
                GPUCount: &count,
                Pool:     []string{"RTX 4090<=2.60", "RTX 4090D<=2.20"},
                AutoDL:   cloud.AutoDLProfile{ExpandDataDiskGB: &disk},
            },
        },
    }
    r := Resources{Settings: settings, CWD: t.TempDir()}
    name := "old"
    got, err := r.CloudPreview(context.Background(), CloudAcquireInput{
        Name:         "copy",
        CloneFrom:    &name,
        Plan:         CloudPlanInput{Profile: "train"},
        RemoteBase:   "~/projects",
        Limit:        100,
        ReadyTimeout: time.Minute,
    })
    if err != nil {
        t.Fatal(err)
    }
    if got.Plan.AutoDL.ExpandDataDiskGB != 120 || got.Plan.Requirements.GPUCount != 4 {
        t.Fatalf("clone preview dropped profile disk/gpu_count overrides: %+v", got.Plan)
    }
    if got.Sources["autodl.expand_data_disk_gb"] != "user resources.train" || got.Sources["gpu_count"] != "user resources.train" {
        t.Fatalf("clone preview overwrote profile provenance: %+v", got.Sources)
    }
    if got.Sources["pool"] != "user cloud.safety" {
        t.Fatalf("expected pool safety provenance, got %q", got.Sources["pool"])
    }
}
