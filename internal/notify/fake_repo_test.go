package notify

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/google/uuid"
)

var (
	hhHome  = domain.DefaultHouseholdID
	hhOther = domain.HouseholdID(uuid.MustParse("00000000-0000-0000-0000-0000000000b2"))
)

var (
	_ OutboxRepo = (*fakeRepo)(nil)
	_ OutboxRepo = (*store.NotificationRepo)(nil)
)

// outboxKey mirrors the notifications table's unique (household_id, dedupe_key).
type outboxKey struct {
	hh        domain.HouseholdID
	dedupeKey string
}

// fakeRepo is an in-memory notifications table behaving as
// store.NotificationRepo does: inserts do nothing on a key its household
// already holds, and marking a row that household does not hold is
// store.ErrNotFound.
type fakeRepo struct {
	mu sync.Mutex

	rows       map[outboxKey]*store.Notification
	claimCalls int

	// markErr fails MarkSent and MarkFailed for the households it names.
	markErr map[domain.HouseholdID]error
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{rows: make(map[outboxKey]*store.Notification)}
}

func (r *fakeRepo) insert(n store.Notification) bool {
	k := outboxKey{n.HouseholdID, n.DedupeKey}
	if _, exists := r.rows[k]; exists {
		return false
	}
	r.rows[k] = &n
	return true
}

func (r *fakeRepo) Claim(_ context.Context, hh domain.HouseholdID, dedupeKey, kind string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.claimCalls++
	return r.insert(store.Notification{
		HouseholdID: hh,
		DedupeKey:   dedupeKey,
		Kind:        kind,
		Status:      store.NotificationClaimed,
		ClaimedAt:   time.Now(),
	}), nil
}

func (r *fakeRepo) MarkSent(_ context.Context, hh domain.HouseholdID, dedupeKey string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.markErr[hh]; err != nil {
		return err
	}
	row, ok := r.rows[outboxKey{hh, dedupeKey}]
	if !ok {
		return store.ErrNotFound
	}
	row.Status = store.NotificationSent
	return nil
}

func (r *fakeRepo) MarkFailed(_ context.Context, hh domain.HouseholdID, dedupeKey, lastError string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.markErr[hh]; err != nil {
		return err
	}
	row, ok := r.rows[outboxKey{hh, dedupeKey}]
	if !ok {
		return store.ErrNotFound
	}
	row.Status = store.NotificationFailed
	row.LastError = lastError
	row.Attempts++
	return nil
}

func (r *fakeRepo) RecordSkipped(_ context.Context, hh domain.HouseholdID, dedupeKey, kind string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.insert(store.Notification{
		HouseholdID: hh,
		DedupeKey:   dedupeKey,
		Kind:        kind,
		Status:      store.NotificationSkipped,
		ClaimedAt:   time.Now(),
	})
	return nil
}

func (r *fakeRepo) StaleClaims(_ context.Context, olderThan time.Time) ([]store.Notification, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []store.Notification{}
	for _, row := range r.rows {
		if row.Status == store.NotificationClaimed && row.ClaimedAt.Before(olderThan) {
			out = append(out, *row)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].ClaimedAt.Equal(out[j].ClaimedAt) {
			return out[i].ClaimedAt.Before(out[j].ClaimedAt)
		}
		return out[i].HouseholdID.String() < out[j].HouseholdID.String()
	})
	return out, nil
}

// seedCrashedClaim plants what a process leaves behind when it dies after
// Claim: an hour-old 'claimed' row that no SendOnce in this test ever held.
func (r *fakeRepo) seedCrashedClaim(hh domain.HouseholdID, dedupeKey, body string, attempts int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.insert(store.Notification{
		HouseholdID: hh,
		DedupeKey:   dedupeKey,
		Kind:        "digest",
		Status:      store.NotificationClaimed,
		ClaimedAt:   time.Now().Add(-time.Hour),
		Attempts:    attempts,
		Body:        body,
	})
}

// row returns a copy of hh's row for dedupeKey, or the zero Notification
// (Status "") when that household holds none.
func (r *fakeRepo) row(hh domain.HouseholdID, dedupeKey string) store.Notification {
	r.mu.Lock()
	defer r.mu.Unlock()
	if row, ok := r.rows[outboxKey{hh, dedupeKey}]; ok {
		return *row
	}
	return store.Notification{}
}

func (r *fakeRepo) all() []store.Notification {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.Notification, 0, len(r.rows))
	for _, row := range r.rows {
		out = append(out, *row)
	}
	return out
}
