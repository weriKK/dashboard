package backend

import (
	"database/sql"
	"fmt"
	"log"
	"math"
	"sort"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

var (
	db *sql.DB
	// TokenWeights is the in-memory source of truth for token ranking.
	// TokenWeightMu guards it and must stay short-held: never hold it
	// across disk or network I/O (same rule as FeedCacheMu in types.go).
	TokenWeights  map[string]float64
	TokenWeightMu sync.RWMutex
)

// OpenStore opens the SQLite database and creates tables if needed
func OpenStore(dbPath string) error {
	var err error
	db, err = sql.Open("sqlite", dbPath)
	if err != nil {
		return fmt.Errorf("failed to open database: %w", err)
	}

	// WAL mode for better concurrent read performance
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		return fmt.Errorf("failed to set WAL mode: %w", err)
	}

	if err := createTables(); err != nil {
		return fmt.Errorf("failed to create tables: %w", err)
	}

	return nil
}

func createTables() error {
	_, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS click_events (
			id         INTEGER PRIMARY KEY AUTOINCREMENT,
			item_key   TEXT NOT NULL,
			title      TEXT NOT NULL,
			link       TEXT NOT NULL,
			source     TEXT NOT NULL,
			category   TEXT NOT NULL,
			clicked_at DATETIME NOT NULL
		);

		CREATE TABLE IF NOT EXISTS token_weights (
			token      TEXT PRIMARY KEY,
			weight     REAL NOT NULL,
			updated_at DATETIME NOT NULL
		);
	`)
	return err
}

// clickDedupWindow suppresses repeated weight updates for the same item
// clicked within this window (impatient double-clicks, re-reports).
const clickDedupWindow = 24 * time.Hour

// decaySkipWindowDays skips decay for tokens whose weight was updated within
// the last 12 hours: their weight was just set by a click or an earlier
// decay pass, so re-decaying it in the same hour would double-apply.
const decaySkipWindowDays = 0.5

// SaveClickEvent persists a single click event and updates token weights.
// The event is always recorded, but weights are only updated the first time
// an item is clicked within clickDedupWindow to prevent one misclick from
// being amplified into a strong (mis)signal.
func SaveClickEvent(feedback ClickFeedback) error {
	var recentClicks int
	err := db.QueryRow(
		`SELECT COUNT(*) FROM click_events WHERE item_key = ? AND clicked_at > ?`,
		feedback.ItemKey, time.Now().Add(-clickDedupWindow),
	).Scan(&recentClicks)
	if err != nil {
		return fmt.Errorf("failed to check click dedup: %w", err)
	}

	_, err = db.Exec(
		`INSERT INTO click_events (item_key, title, link, source, category, clicked_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		feedback.ItemKey, feedback.ItemTitle, feedback.ItemLink,
		feedback.Source, feedback.Category, feedback.Timestamp,
	)
	if err != nil {
		return fmt.Errorf("failed to save click event: %w", err)
	}

	if recentClicks > 0 {
		log.Printf("Click event recorded but weights not updated (duplicate within 24h): %s", feedback.ItemTitle)
		return nil
	}

	tokens := Tokenize(feedback.ItemTitle)
	if len(tokens) == 0 {
		return nil
	}

	// Each token gets an equal share of the click weight
	weightPerToken := Cfg.ML.ClickWeight / float64(len(tokens))

	// Accumulate in memory under the lock, then persist outside it: the
	// disk write must not block dashboard reads (TokenWeightMu is short-held).
	TokenWeightMu.Lock()
	for _, token := range tokens {
		TokenWeights[token] += weightPerToken
	}
	TokenWeightMu.Unlock()

	// Persist the increment rather than the absolute weight, so a concurrent
	// click or decay pass cannot overwrite this write with a stale value.
	now := time.Now()
	for _, token := range tokens {
		_, err := db.Exec(
			`INSERT INTO token_weights (token, weight, updated_at) VALUES (?, ?, ?)
			 ON CONFLICT(token) DO UPDATE SET weight = weight + ?, updated_at = ?`,
			token, weightPerToken, now, weightPerToken, now,
		)
		if err != nil {
			log.Printf("Failed to save token weight for %q: %v", token, err)
		}
	}

	return nil
}

// LoadTokenWeights reads all token weights from the database into memory
func LoadTokenWeights() error {
	TokenWeightMu.Lock()
	defer TokenWeightMu.Unlock()

	TokenWeights = make(map[string]float64)

	rows, err := db.Query("SELECT token, weight FROM token_weights")
	if err != nil {
		return fmt.Errorf("failed to load token weights: %w", err)
	}
	defer rows.Close()

	count := 0
	for rows.Next() {
		var token string
		var weight float64
		if err := rows.Scan(&token, &weight); err != nil {
			return fmt.Errorf("failed to scan token weight: %w", err)
		}
		TokenWeights[token] = weight
		count++
	}

	log.Printf("Loaded %d token weights from database", count)
	return rows.Err()
}

// ApplyTokenDecay multiplies all token weights by the decay factor and persists them.
// Call this on a schedule, not per request: main.go runs it once at startup
// and then hourly (see the decay ticker in main.go).
func ApplyTokenDecay() error {
	decay := Cfg.ML.TokenDecayPerDay
	if decay <= 0 || decay >= 1 {
		return nil
	}

	TokenWeightMu.Lock()
	defer TokenWeightMu.Unlock()

	now := time.Now()
	rows, err := db.Query("SELECT token, weight, updated_at FROM token_weights")
	if err != nil {
		return fmt.Errorf("failed to read token weights for decay: %w", err)
	}
	defer rows.Close()

	type entry struct {
		token     string
		weight    float64
		updatedAt time.Time
	}
	var entries []entry
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.token, &e.weight, &e.updatedAt); err != nil {
			return err
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, e := range entries {
		daysSinceUpdate := now.Sub(e.updatedAt).Hours() / 24
		if daysSinceUpdate < decaySkipWindowDays {
			continue // skip very recent entries
		}
		decayed := e.weight * math.Pow(decay, daysSinceUpdate)
		TokenWeights[e.token] = decayed

		if _, err := tx.Exec(
			"UPDATE token_weights SET weight = ?, updated_at = ? WHERE token = ?",
			decayed, now, e.token,
		); err != nil {
			return err
		}
	}

	return tx.Commit()
}

// PruneOldEvents removes click events older than the retention window
func PruneOldEvents(retentionDays int) error {
	cutoff := time.Now().AddDate(0, 0, -retentionDays)
	result, err := db.Exec("DELETE FROM click_events WHERE clicked_at < ?", cutoff)
	if err != nil {
		return fmt.Errorf("failed to prune old events: %w", err)
	}
	deleted, _ := result.RowsAffected()
	if deleted > 0 {
		log.Printf("Pruned %d click events older than %d days", deleted, retentionDays)
	}
	return nil
}

// CountClickEvents returns the total number of stored click events
func CountClickEvents() (int64, error) {
	var count int64
	err := db.QueryRow("SELECT COUNT(*) FROM click_events").Scan(&count)
	return count, err
}

// AdminRecentClicksDefault is the number of recent click events the admin
// status endpoint reports (used by getAdminDBInfo in admin.go).
const AdminRecentClicksDefault = 20

// RecentClickEvents returns the most recent click events, newest first
func RecentClickEvents(limit int) ([]AdminClickEvent, error) {
	rows, err := db.Query(
		`SELECT id, title, source, category, clicked_at FROM click_events
		 ORDER BY clicked_at DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	events := []AdminClickEvent{}
	for rows.Next() {
		var e AdminClickEvent
		var clickedAt time.Time
		if err := rows.Scan(&e.ID, &e.Title, &e.Source, &e.Category, &clickedAt); err != nil {
			return nil, err
		}
		e.ClickedAt = clickedAt.UTC().Format(time.RFC3339)
		events = append(events, e)
	}
	return events, rows.Err()
}

// AdminTopTokensDefault is the number of tokens the admin status endpoint
// reports (used by getAdminMLInfo in admin.go).
const AdminTopTokensDefault = 25

// TopTokens returns the highest-weighted tokens, descending by weight.
// Caller must hold TokenWeightMu (at least read lock).
func TopTokens(n int) []AdminTokenWeight {
	type tw struct {
		token  string
		weight float64
	}
	all := make([]tw, 0, len(TokenWeights))
	for token, weight := range TokenWeights {
		all = append(all, tw{token, weight})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].weight > all[j].weight })
	if len(all) > n {
		all = all[:n]
	}
	result := make([]AdminTokenWeight, 0, len(all))
	for _, t := range all {
		result = append(result, AdminTokenWeight{Token: t.token, Weight: t.weight})
	}
	return result
}

// ResetTokenWeights deletes all token weights from the DB and clears memory
func ResetTokenWeights() error {
	TokenWeightMu.Lock()
	defer TokenWeightMu.Unlock()

	if _, err := db.Exec("DELETE FROM token_weights"); err != nil {
		return fmt.Errorf("failed to clear token weights: %w", err)
	}
	TokenWeights = make(map[string]float64)
	return nil
}

// CloseStore closes the database connection
func CloseStore() {
	if db != nil {
		db.Close()
	}
}
