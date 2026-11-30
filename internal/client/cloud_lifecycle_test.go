package client

import (
    "context"
    "errors"
    "path/filepath"
    "reflect"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/state/local"
)

func TestCloudPowerNoGPUStartNoStockHintAndCloudRelease(t *testing.T) {
    p := &cloudProviderFixture{
        getStatus: func(_ int, r cloud.Ref) (cloud.Instance, error) {
            return cloud.Instance{Ref: r, Status: "stopped"}, nil
        },
    }
    r, _, oldBinding := cloudResourcesFixture(t, p, &cloudBindOps{})

    // 1. Start --no-gpu passes NoGPU to approval and provider.
    var gotApproval CloudApproval
    res, err := r.CloudPower(context.Background(), CloudPowerInput{
        ID: "gpu", Start: true, NoGPU: true,
    }, func(_ context.Context, a CloudApproval) error {
        gotApproval = a
        return nil
    })
    if err != nil || !gotApproval.NoGPU || gotApproval.Operation != "start" || p.startNoGPU != 1 || res.Receipt.Status != "accepted" {
        t.Fatalf("unexpected no-gpu CloudPower: res=%+v err=%v approval=%+v noGPU=%d", res, err, gotApproval, p.startNoGPU)
    }

    // 2. Normal Start hitting NO_STOCK returns code NO_STOCK + Target + Hint for CLI next_actions.
    p.startErr = &cloud.APIError{Code: "NO_STOCK", NoStock: true}
    _, err = r.CloudPower(context.Background(), CloudPowerInput{ID: "gpu", Start: true, Yes: true}, nil)
    var f *fault.Error
    if !errors.As(err, &f) || f.Code != "NO_STOCK" || f.Hint != "cloud_start_no_stock_hint" || f.Params["Target"] != "gpu" {
        t.Fatalf("expected structured NO_STOCK with start hint, got %#v", err)
    }

    // 3. CloudRelease requires approval and releases via write-ahead receipt.
    if _, err := r.CloudRelease(context.Background(), CloudReleaseInput{ID: "gpu"}, nil); err == nil {
        t.Fatal("CloudRelease succeeded without --yes or approval callback")
    }
    var relApproval CloudApproval
    relRes, err := r.CloudRelease(context.Background(), CloudReleaseInput{ID: "gpu"}, func(_ context.Context, a CloudApproval) error {
        relApproval = a
        return nil
    })
    if err != nil || relApproval.Operation != "release" || relRes.Receipt == nil || relRes.Receipt.Operation != "release" || relRes.Receipt.Status != "completed" || !reflect.DeepEqual(p.released, []cloud.Ref{oldBinding.Ref}) {
        t.Fatalf("unexpected CloudRelease: res=%+v err=%v approval=%+v released=%v", relRes, err, relApproval, p.released)
    }
}

type failingSecretStore struct{ err error }

func (f failingSecretStore) Get(context.Context, string) (string, error) { return "", f.err }

func (f failingSecretStore) Set(context.Context, string, string) error { return f.err }

func (f failingSecretStore) Delete(context.Context, string) error { return f.err }

type memSecretStore struct{ data map[string]string }

func (m *memSecretStore) Get(_ context.Context, k string) (string, error) {
    v, ok := m.data[k]
    if !ok {
        return "", errors.New("not found")
    }
    return v, nil
}

func (m *memSecretStore) Set(_ context.Context, k, v string) error { m.data[k] = v; return nil }

func (m *memSecretStore) Delete(_ context.Context, k string) error { delete(m.data, k); return nil }

func TestLoginSwitchingCredentialStoreSkipsBrokenOldStoreAndAccountMutationsRefreshSettings(t *testing.T) {
    r, _, _ := cloudResourcesFixture(t, &cloudProviderFixture{}, &cloudBindOps{})
    ctx := context.Background()
    fileStore := &memSecretStore{data: map[string]string{}}
    r.Auth = &cloud.Authentication{
        Keyring: failingSecretStore{err: errors.New("broken keyring")},
        Files:   fileStore,
        Authenticate: func(_ context.Context, in cloud.LoginInput) (cloud.Session, error) {
            return cloud.Session{
                Identity:  cloud.Identity{Kind: "main", ID: "u-1", Username: in.Username},
                Username:  in.Username,
                PhoneArea: "+86",
                DeviceID:  "dev-1",
                Token:     "tok-1",
                Standard:  true,
            }, nil
        },
    }
    // Existing account points to broken keyring.
    oldAcc := cloud.Account{
        Provider:       "autodl",
        DefaultProduct: "standard",
        Credential: cloud.CredentialRef{
            Mode: "session", Key: "s_oldkey", Store: "keyring",
            Identity: cloud.Identity{Kind: "main", ID: "u-1", Username: "13800000000"},
        },
    }
    if _, err := r.AddCloudAccount(ctx, CloudAccountInput{Name: "acct", Account: oldAcc, Replace: true}); err != nil {
        t.Fatal(err)
    }
    if _, ok := r.Settings.Cloud.Accounts["acct"]; !ok {
        t.Fatal("AddCloudAccount did not refresh r.Settings")
    }
    // Switching explicitly to --credential-store file must NOT read the broken keyring.
    targetStore := "file"
    res, err := r.Login(ctx, LoginInput{
        Name:            "acct",
        Username:        "13800000000",
        CredentialStore: &targetStore,
    }, CallPolicy{}, LoginPrompts{
        Password: func(context.Context) ([]byte, error) { return []byte("pw"), nil },
    })
    if err != nil || res.Store != "file" {
        t.Fatalf("switching credential store failed: res=%+v err=%v", res, err)
    }
    if _, err := r.RemoveCloudAccount(ctx, "acct"); err != nil {
        t.Fatal(err)
    }
    if _, ok := r.Settings.Cloud.Accounts["acct"]; ok {
        t.Fatal("RemoveCloudAccount did not refresh r.Settings")
    }
}

func TestCloudRequestsRetainsReadableRecoveryIDs(t *testing.T) {
    ctx := context.Background()
    state := local.New(t.TempDir())
    t.Cleanup(func() { _ = state.Close() })
    store := cloud.Receipts{Dir: filepath.Dir(state.Path), Store: state}
    now := time.Now().UTC()
    good, err := store.New(cloud.Receipt{
        Operation: "acquire", Account: "demo", Status: "uncertain",
        Settings: cloud.Account{Provider: "autodl", DefaultProduct: "pro", Credential: cloud.CredentialRef{Mode: "developer", Env: "TEST_TOKEN"}},
        Plan:     cloud.Plan{Product: "pro"}, CreatedAt: now, Deadline: now.Add(time.Minute),
    })
    if err != nil {
        t.Fatal(err)
    }
    if err := store.Save(good); err != nil {
        t.Fatal(err)
    }
    if err := state.SaveCloudRequest(ctx, "c_000000000000000000000000", now.Add(-time.Hour).Format(time.RFC3339Nano), []byte(`{"format_version":999}`)); err != nil {
        t.Fatal(err)
    }
    resources := Resources{Cloud: &cloud.Service{Receipts: store}}
    result, err := resources.CloudRequests(ctx, CloudSelect{})
    if err == nil || len(result.Requests) != 1 || result.Requests[0].ID != good.ID {
        t.Fatalf("partial recovery inventory: %+v, %v", result, err)
    }
}
