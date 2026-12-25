package cli

import (
    "context"

    "github.com/elebirds/loaf/internal/client"
)

func (c *invocation) check(ctx context.Context) (any, error) {
    v := c.grammar.Check
    result, err := c.app.Machines.Check(ctx, client.CheckInput{
        Target:  c.grammar.Target,
        Timeout: v.Timeout, Runner: v.Runner, Policy: c.policy,
    })
    if result == nil {
        return nil, err
    }
    return c.output.check(*result), err
}
