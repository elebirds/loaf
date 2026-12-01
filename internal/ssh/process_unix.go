//go:build !windows

package ssh

import (
    "errors"
    "os"
    "os/exec"
    "syscall"
    "time"
)

func ownProcess(cmd *exec.Cmd) (processOwner, error) {
    return processOwner{close: func() {}, started: func() error { return nil }}, nil
}

func cancelTransfer(cmd *process, graceful bool) func() {
    cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
    if graceful {
        cmd.WaitDelay = 3 * time.Second
        cmd.Cancel = func() error {
            err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
            if errors.Is(err, syscall.ESRCH) {
                return os.ErrProcessDone
            }
            return err
        }
        return func() {
            if cmd.Process == nil {
                return
            }
            pgid := cmd.Process.Pid
            // Let rsync's child receiver finish unlinking partial temporary files
            // after the leader exits, before sweeping any wedged group member.
            deadline := time.Now().Add(2 * time.Second)
            for {
                if errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH) {
                    return
                }
                if !time.Now().Before(deadline) {
                    _ = syscall.Kill(-pgid, syscall.SIGKILL)
                    return
                }
                time.Sleep(10 * time.Millisecond)
            }
        }
    }
    cmd.Cancel = func() error {
        err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
        if errors.Is(err, syscall.ESRCH) {
            return os.ErrProcessDone
        }
        return err
    }
    return func() {}
}

func cancelForeground(cmd *process) {
    cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
    cmd.WaitDelay = time.Second
}
