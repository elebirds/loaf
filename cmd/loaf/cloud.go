package main

import (
    "context"
    "strconv"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/ssh"
)

func cloudConnection(open cloud.OpenProvider) ssh.ResolveConnection {
    return func(ctx context.Context, target config.Target) (config.Target, string, error) {
        connection, err := resolveCloudConnection(ctx, open, *target.Cloud)
        if err != nil {
            return config.Target{}, "", err
        }
        return resolvedCloudTarget(target, connection), connection.Password, nil
    }
}

func resolveCloudConnection(ctx context.Context, open cloud.OpenProvider, b cloud.Binding) (cloud.Connection, error) {
    if b.Ref.Provider == "colab" {
        return cloud.Connection{}, fault.New("UNSUPPORTED_CAPABILITY", "cloud_colab_ssh_unsupported", nil)
    }
    p, err := open(ctx, b.Ref.Account, b.Settings, b.Ref.Product)
    if err != nil {
        return cloud.Connection{}, cloud.Failure(err)
    }
    connection, err := p.Connection(ctx, b.Ref)
    return connection, cloud.Failure(err)
}

func resolvedCloudTarget(target config.Target, connection cloud.Connection) config.Target {
    target.Cloud = nil
    target.Destination = connection.User + "@" + connection.Host
    target.Args = append([]string{"-p", strconv.Itoa(connection.Port)}, target.Args...)
    return target
}
