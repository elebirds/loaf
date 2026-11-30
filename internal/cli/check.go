package cli

import (
    "context"

    "github.com/elebirds/loaf/internal/client"
)

func (c *invocation) check(ctx context.Context) (any, error) {
    v := c.grammar.Check
    var result client.CheckOutcome
    err := c.input.WithNative(ctx, func() error {
        var callErr error
        result, callErr = c.app.Machines.Check(ctx, client.CheckInput{
            Target: c.grammar.Target, Targets: v.Targets.Values,
            Timeout: v.Timeout, Runner: v.Runner, Report: v.Report, Policy: c.policy,
        })
        return callErr
    })
    if result.Single != nil {
        return c.output.check(*result.Single), err
    }
    if result.Batch != nil {
        return c.output.checks(*result.Batch), err
    }
    return nil, err
}
