package capture

import (
	"context"
	"errors"
)

const budgetBytes uint64 = 5 << 30

var errBudget = errors.New("workspace captures exceed the profile budget")

func checkBudget(ctx context.Context, root string, budget uint64) error {
	used, _, err := measureProfile(ctx, root)
	if err == nil && used > budget {
		return errBudget
	}
	return err
}
