package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
)

var errBudgetSpent = errors.New("request budget spent")

// reserveBudget admits one request against key: at most max per window, and,
// when gaps is given, at least gaps[n-1] since the previous request once n have
// been made (the last gap repeats). Every write is a compare-and-swap on the
// row it read, and a lost race is a refusal: two concurrent requests cannot
// both spend the last slot.
func (s *Service) reserveBudget(ctx context.Context, key string, window time.Duration, max int, gaps []time.Duration) error {
	now := db.Now()
	var count int
	var windowStart, lastAt int64
	err := s.db.QueryRowContext(ctx,
		`SELECT count, window_start, last_at FROM request_budgets WHERE key = ?`, key).
		Scan(&count, &windowStart, &lastAt)
	if errors.Is(err, sql.ErrNoRows) {
		res, err := s.db.ExecContext(ctx, `
			INSERT INTO request_budgets (key, count, window_start, last_at) VALUES (?, 1, ?, ?)
			ON CONFLICT (key) DO NOTHING`, key, now, now)
		if err != nil {
			return fmt.Errorf("reserve request budget: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 1 {
			return nil
		}
		return errBudgetSpent
	}
	if err != nil {
		return fmt.Errorf("read request budget: %w", err)
	}

	if windowStart < now-window.Milliseconds() {
		res, err := s.db.ExecContext(ctx, `
			UPDATE request_budgets SET count = 1, window_start = ?, last_at = ?
			WHERE key = ? AND window_start = ? AND count = ?`, now, now, key, windowStart, count)
		if err != nil {
			return fmt.Errorf("renew request budget: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 1 {
			return nil
		}
		return errBudgetSpent
	}
	if count >= max {
		return errBudgetSpent
	}
	if len(gaps) > 0 && count > 0 {
		gap := gaps[min(count-1, len(gaps)-1)]
		if now-lastAt < gap.Milliseconds() {
			return errBudgetSpent
		}
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE request_budgets SET count = request_budgets.count + 1, last_at = ?
		WHERE key = ? AND count = ? AND last_at = ?`, now, key, count, lastAt)
	if err != nil {
		return fmt.Errorf("spend request budget: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	return errBudgetSpent
}
