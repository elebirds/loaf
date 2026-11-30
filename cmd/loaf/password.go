package main

import (
    "context"
    "os"

    "github.com/elebirds/loaf/internal/cli/prompt"
)

func terminalPassword(ctx context.Context) ([]byte, error) {
    return prompt.ReadTerminalSecret(ctx, os.Stdin, 4096)
}
