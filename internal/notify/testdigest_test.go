package notify

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
)

// fakeNotifier records SendOnce calls without touching Discord or a repo.
type fakeNotifier struct {
	hh        domain.HouseholdID
	dedupeKey string
	kind      string
	msg       Message
	calls     int
}

func (f *fakeNotifier) SendOnce(_ context.Context, hh domain.HouseholdID, dedupeKey, kind string, msg Message) error {
	f.calls++
	f.hh, f.dedupeKey, f.kind, f.msg = hh, dedupeKey, kind, msg
	return nil
}

func TestRunSendTestDigestSendsForTheHouseholdGiven(t *testing.T) {
	fixed := time.Date(2026, 9, 11, 9, 0, 0, 0, time.UTC)

	for _, hh := range []domain.HouseholdID{hhHome, hhOther} {
		t.Run(hh.String(), func(t *testing.T) {
			n := &fakeNotifier{}

			if err := RunSendTestDigest(context.Background(), n, hh, "https://example.com", func() time.Time { return fixed }); err != nil {
				t.Fatalf("RunSendTestDigest: %v", err)
			}
			if n.calls != 1 {
				t.Fatalf("SendOnce called %d times, want 1", n.calls)
			}
			if n.hh != hh {
				t.Errorf("household = %s, want %s", n.hh, hh)
			}
			want := fmt.Sprintf("test:%d", fixed.Unix())
			if n.dedupeKey != want {
				t.Errorf("dedupeKey = %q, want %q", n.dedupeKey, want)
			}
			if isEmptyMessage(n.msg) {
				t.Error("RunSendTestDigest sent an empty message")
			}
			if want := "Sillgrove test digest"; n.msg.Title != want {
				t.Errorf("Title = %q, want %q", n.msg.Title, want)
			}
		})
	}
}

func TestRunSendTestDigestDefaultsNowFuncWhenNil(t *testing.T) {
	n := &fakeNotifier{}
	before := time.Now().Unix()
	if err := RunSendTestDigest(context.Background(), n, hhHome, "https://example.com", nil); err != nil {
		t.Fatalf("RunSendTestDigest: %v", err)
	}
	after := time.Now().Unix()
	want := fmt.Sprintf("test:%d", before)
	wantAlt := fmt.Sprintf("test:%d", after)
	if n.dedupeKey != want && n.dedupeKey != wantAlt {
		t.Errorf("dedupeKey = %q, want %q or %q", n.dedupeKey, want, wantAlt)
	}
}
