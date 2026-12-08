package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/marmutapp/superbased-observer/internal/turnkind"
)

// newKindsCmd is the parent for turn-kind backfill and management.
func newKindsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "kinds",
		Short: "Turn-kind classification (backfill, stats)",
		Long: "Manage the turn_kind column on api_turns (§5.1, api-intelligence.md).\n" +
			"The live router classifies routed sessions; this command backfills\n" +
			"the rest using the deterministic offline classifier (internal/turnkind).",
	}
	cmd.AddCommand(newKindsBackfillCmd())
	cmd.AddCommand(newKindsStatsCmd())
	return cmd
}

func newKindsBackfillCmd() *cobra.Command {
	var (
		configPath string
		sinceStr   string
		batchSize  int
		dryRun     bool
		jsonOut    bool
	)
	cmd := &cobra.Command{
		Use:   "backfill [--since=RFC3339] [--batch=N]",
		Short: "Backfill NULL turn_kind on api_turns using the offline classifier",
		Long: "Scans api_turns rows where turn_kind IS NULL (or empty) and classifies\n" +
			"each using the deterministic offline heuristic (internal/turnkind).\n\n" +
			"Idempotent: only fills NULL/empty rows. Re-running is safe.\n\n" +
			"--since limits to turns with timestamp >= given time (RFC3339).\n" +
			"--batch controls how many rows to process per transaction (default 1000).\n" +
			"--dry-run prints what would be updated without writing.",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			var since *time.Time
			if sinceStr != "" {
				t, err := time.Parse(time.RFC3339, sinceStr)
				if err != nil {
					return fmt.Errorf("parse --since: %w", err)
				}
				since = &t
			}

			_, database, cleanup, err := loadConfigAndDB(ctx, configPath)
			if err != nil {
				return err
			}
			defer cleanup()

			res, err := kindsBackfill(ctx, database, kindsBackfillOptions{Since: since, Batch: batchSize, DryRun: dryRun}, func(batch []kindsUpdate, scanned, updated, lastID int64) {
				if jsonOut {
					for _, u := range batch {
						fmt.Printf("%d %s %s\n", u.ID, u.Kind, u.Rule)
					}
				} else {
					fmt.Fprintf(cmd.OutOrStdout(), "\rProcessed %d, updated %d, last id %d...", scanned, updated, lastID)
				}
			})
			if err != nil {
				return err
			}
			totalScanned, totalUpdated := res.Scanned, res.Updated

			if !jsonOut {
				fmt.Fprintf(cmd.OutOrStdout(), "\nDone: scanned %d, updated %d\n", totalScanned, totalUpdated)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&configPath, "config", "", "Path to config.toml (defaults to ~/.observer/config.toml)")
	cmd.Flags().StringVar(&sinceStr, "since", "", "Only process turns with timestamp >= this RFC3339 time")
	cmd.Flags().IntVar(&batchSize, "batch", 1000, "Rows per batch")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Print what would be updated without writing")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Emit JSON lines (id kind rule)")
	return cmd
}

func newKindsStatsCmd() *cobra.Command {
	var (
		configPath string
		jsonOut    bool
	)
	cmd := &cobra.Command{
		Use:   "stats",
		Short: "Show turn_kind distribution on api_turns",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			_, database, cleanup, err := loadConfigAndDB(ctx, configPath)
			if err != nil {
				return err
			}
			defer cleanup()

			stats, total, err := kindsStats(ctx, database)
			if err != nil {
				return err
			}

			if jsonOut {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(map[string]any{ // GET /api/kinds/stats serves the same object
					"total":   total,
					"by_kind": stats,
				})
			}

			fmt.Fprintln(cmd.OutOrStdout(), "turn_kind distribution:")
			for _, s := range stats {
				pct := float64(s.Count) * 100 / float64(total)
				fmt.Fprintf(cmd.OutOrStdout(), "  %-18s %10d  (%5.1f%%)\n", s.Kind, s.Count, pct)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "  %-18s %10d  (100%%)\n", "TOTAL", total)
			return nil
		},
	}
	cmd.Flags().StringVar(&configPath, "config", "", "Path to config.toml (defaults to ~/.observer/config.toml)")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Emit JSON")
	return cmd
}

// kindsUpdate is one api_turns row `kinds backfill` classifies.
type kindsUpdate struct {
	ID   int64  `json:"id"`
	Kind string `json:"kind"`
	Rule string `json:"rule"`
}

// kindsBackfillOptions are `observer kinds backfill`'s flags.
type kindsBackfillOptions struct {
	Since  *time.Time
	Batch  int
	DryRun bool
}

// kindsBackfillResult is what a backfill scanned and classified (with
// DryRun, what it would have written).
type kindsBackfillResult struct {
	Scanned int64 `json:"scanned"`
	Updated int64 `json:"updated"`
	DryRun  bool  `json:"dry_run"`
}

// kindsBackfill fills NULL/empty turn_kind on api_turns with the offline
// classifier, opts.Batch rows per transaction (`observer kinds backfill`
// and POST /api/kinds/backfill). onBatch (may be nil) sees each batch's
// classified rows and the running totals. Idempotent: only NULL/empty rows.
func kindsBackfill(ctx context.Context, database *sql.DB, opts kindsBackfillOptions, onBatch func(batch []kindsUpdate, scanned, updated, lastID int64)) (kindsBackfillResult, error) {
	if opts.Batch <= 0 {
		opts.Batch = 1000
	}
	var totalUpdated int64
	var totalScanned int64
	var lastID int64

	for {
		// Select a batch of rows with NULL/empty turn_kind
		var q string
		var args []any
		if opts.Since != nil {
			q = `
					SELECT id, model, provider, input_tokens, output_tokens,
					       cache_read_tokens, cache_creation_tokens,
					       tool_use_count, message_count, session_id,
					       timestamp
					FROM api_turns
					WHERE (turn_kind IS NULL OR turn_kind = '')
					  AND id > ?
					  AND timestamp >= ?
					ORDER BY id ASC
					LIMIT ?
				`
			args = []any{lastID, opts.Since.Format(time.RFC3339Nano), opts.Batch}
		} else {
			q = `
					SELECT id, model, provider, input_tokens, output_tokens,
					       cache_read_tokens, cache_creation_tokens,
					       tool_use_count, message_count, session_id,
					       timestamp
					FROM api_turns
					WHERE (turn_kind IS NULL OR turn_kind = '')
					  AND id > ?
					ORDER BY id ASC
					LIMIT ?
				`
			args = []any{lastID, opts.Batch}
		}
		rows, err := database.QueryContext(ctx, q, args...)
		if err != nil {
			return kindsBackfillResult{}, fmt.Errorf("select batch: %w", err)
		}

		type turnRow struct {
			id                  int64
			model               string
			provider            string
			inputTokens         sql.NullInt64
			outputTokens        sql.NullInt64
			cacheReadTokens     sql.NullInt64
			cacheCreationTokens sql.NullInt64
			toolUseCount        sql.NullInt64
			messageCount        sql.NullInt64
			sessionID           string
			timestampStr        string
		}

		var batch []turnRow
		for rows.Next() {
			var r turnRow
			if err := rows.Scan(&r.id, &r.model, &r.provider, &r.inputTokens,
				&r.outputTokens, &r.cacheReadTokens, &r.cacheCreationTokens,
				&r.toolUseCount, &r.messageCount, &r.sessionID, &r.timestampStr); err != nil {
				_ = rows.Close()
				return kindsBackfillResult{}, fmt.Errorf("scan: %w", err)
			}
			batch = append(batch, r)
			lastID = r.id
		}
		if err := rows.Close(); err != nil {
			return kindsBackfillResult{}, fmt.Errorf("close rows: %w", err)
		}

		if len(batch) == 0 {
			break
		}

		totalScanned += int64(len(batch))

		// Classify each row
		var toUpdate []kindsUpdate
		for _, r := range batch {
			in := turnkind.ClassifierInput{
				PromptTokens:     r.inputTokens.Int64,
				ResponseTokens:   r.outputTokens.Int64,
				HasToolUse:       r.toolUseCount.Int64 > 0,
				IsStream:         false, // not stored per-turn currently
				SystemPromptHash: "",    // not stored per-turn currently
				MessageCount:     int(r.messageCount.Int64),
				SessionTurnIndex: 0,  // would need session-level scan
				WasRoutedKind:    "", // not available here
			}
			kind, rule := turnkind.Classify(in)
			if kind != turnkind.KindUnknown && kind != "" {
				toUpdate = append(toUpdate, kindsUpdate{ID: r.id, Kind: string(kind), Rule: rule})
			}
		}

		if len(toUpdate) > 0 && !opts.DryRun {
			// Update in a transaction
			tx, err := database.BeginTx(ctx, nil)
			if err != nil {
				return kindsBackfillResult{}, fmt.Errorf("begin tx: %w", err)
			}
			stmt, err := tx.PrepareContext(ctx, `UPDATE api_turns SET turn_kind = ? WHERE id = ?`)
			if err != nil {
				_ = tx.Rollback()
				return kindsBackfillResult{}, fmt.Errorf("prepare: %w", err)
			}
			for _, u := range toUpdate {
				if _, err := stmt.ExecContext(ctx, u.Kind, u.ID); err != nil {
					_ = stmt.Close()
					_ = tx.Rollback()
					return kindsBackfillResult{}, fmt.Errorf("exec update: %w", err)
				}
			}
			_ = stmt.Close()
			if err := tx.Commit(); err != nil {
				return kindsBackfillResult{}, fmt.Errorf("commit: %w", err)
			}
		}

		totalUpdated += int64(len(toUpdate))

		if onBatch != nil {
			onBatch(toUpdate, totalScanned, totalUpdated, lastID)
		}

		if len(batch) < opts.Batch {
			break
		}
	}

	return kindsBackfillResult{Scanned: totalScanned, Updated: totalUpdated, DryRun: opts.DryRun}, nil
}

// kindStat is one turn_kind's row count.
type kindStat struct {
	Kind  string `json:"kind"`
	Count int64  `json:"count"`
}

// kindsStats is the turn_kind distribution on api_turns (`observer kinds
// stats` and GET /api/kinds/stats). NULL and empty count as "NULL/empty".
func kindsStats(ctx context.Context, database *sql.DB) ([]kindStat, int64, error) {
	rows, err := database.QueryContext(ctx, `
		SELECT COALESCE(NULLIF(turn_kind, ''), 'NULL/empty') AS kind, COUNT(*)
		FROM api_turns
		GROUP BY kind
		ORDER BY COUNT(*) DESC
	`)
	if err != nil {
		return nil, 0, fmt.Errorf("query: %w", err)
	}
	defer rows.Close()
	stats := []kindStat{}
	var total int64
	for rows.Next() {
		var s kindStat
		if err := rows.Scan(&s.Kind, &s.Count); err != nil {
			return nil, 0, fmt.Errorf("scan: %w", err)
		}
		stats = append(stats, s)
		total += s.Count
	}
	return stats, total, rows.Err()
}
