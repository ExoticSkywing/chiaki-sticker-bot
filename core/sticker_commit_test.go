package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tele "gopkg.in/telebot.v3"
)

type stubFloodError struct {
	retryAfter int
}

func (e stubFloodError) Error() string {
	return fmt.Sprintf("telegram: retry after %d (429)", e.retryAfter)
}

func (e stubFloodError) As(target interface{}) bool {
	if fe, ok := target.(*tele.FloodError); ok {
		fe.RetryAfter = e.retryAfter
		return true
	}
	return false
}

func TestStickerCommitPacerAdaptiveBehavior(t *testing.T) {
	p := newStickerCommitPacer()

	if got := p.paceDelay(50 * time.Millisecond); got != 100*time.Millisecond {
		t.Fatalf("paceDelay(50ms) = %s, want 100ms", got)
	}
	if got := p.paceDelay(200 * time.Millisecond); got != 0 {
		t.Fatalf("paceDelay(200ms) = %s, want 0", got)
	}

	p.onFlood()
	if p.minInterval != time.Second {
		t.Fatalf("minInterval after 1st flood = %s, want 1s", p.minInterval)
	}
	if got := p.paceDelay(1200 * time.Millisecond); got != 0 {
		t.Fatalf("paceDelay(1200ms) during 1s cooldown = %s, want 0", got)
	}

	p.onFlood()
	if p.minInterval != 2*time.Second {
		t.Fatalf("minInterval after 2nd flood = %s, want 2s", p.minInterval)
	}
	p.onFlood()
	p.onFlood()
	if p.minInterval != stickerAddFloodMaxInterval {
		t.Fatalf("minInterval capped = %s, want %s", p.minInterval, stickerAddFloodMaxInterval)
	}

	for i := 0; i < stickerAddRecoveryStreak*10; i++ {
		p.onSuccess()
	}
	if p.minInterval != stickerAddBaseInterval {
		t.Fatalf("minInterval after recovery = %s, want %s", p.minInterval, stickerAddBaseInterval)
	}
}

func TestFloodWaitDurationBounds(t *testing.T) {
	tests := []struct {
		retryAfter int
		extra      time.Duration
		want       time.Duration
	}{
		{0, 0, time.Second},
		{8, 0, 8 * time.Second},
		{8, time.Second, 9 * time.Second},
		{300, 0, 120 * time.Second},
	}
	for _, tt := range tests {
		if got := floodWaitDuration(tt.retryAfter, tt.extra); got != tt.want {
			t.Fatalf("floodWaitDuration(%d, %s) = %s, want %s", tt.retryAfter, tt.extra, got, tt.want)
		}
	}
}

func TestExecuteBatchCreateWithRetryFastFloodRetriesFullBatch(t *testing.T) {
	var sizes []int
	reconcileCalls := 0
	var sleeps []time.Duration
	now := time.Unix(1000, 0)

	created, err := executeBatchCreateWithRetry(
		context.Background(),
		"test_set",
		50,
		true,
		func(count int) error {
			sizes = append(sizes, count)
			now = now.Add(300 * time.Millisecond) // fast real 429
			if len(sizes) == 1 {
				return stubFloodError{retryAfter: 8}
			}
			return nil
		},
		func() (int, bool) { return 0, false },
		func(int) bool {
			reconcileCalls++
			return false
		},
		func(d time.Duration) error {
			sleeps = append(sleeps, d)
			now = now.Add(d)
			return nil
		},
		func() time.Time { return now },
	)
	if err != nil {
		t.Fatalf("expected retry to succeed, got error: %v", err)
	}
	if created != 50 {
		t.Fatalf("created = %d, want 50", created)
	}
	if len(sizes) != 2 || sizes[0] != 50 || sizes[1] != 50 {
		t.Fatalf("sizes = %v, want [50 50]", sizes)
	}
	if reconcileCalls != 0 {
		t.Fatalf("reconcileCalls = %d, want 0 for 429 fast-path", reconcileCalls)
	}
	if len(sleeps) != 1 || sleeps[0] != 8*time.Second {
		t.Fatalf("sleeps = %v, want [8s]", sleeps)
	}
}

func TestExecuteBatchCreateWithRetrySlowFloodHalvesWithoutSleeping(t *testing.T) {
	// Simulates a bad source sticker at index 17: batches of 50 and 25 both
	// include index 17 and hang ~8.2s before returning 429; halving to 12
	// excludes index 17 and succeeds immediately with zero wasted 8s sleeps.
	var sizes []int
	var sleeps []time.Duration
	now := time.Unix(1000, 0)

	created, err := executeBatchCreateWithRetry(
		context.Background(),
		"test_set",
		50,
		true,
		func(count int) error {
			sizes = append(sizes, count)
			if count > 17 {
				now = now.Add(8200 * time.Millisecond)
				return stubFloodError{retryAfter: 8}
			}
			now = now.Add(500 * time.Millisecond)
			return nil
		},
		func() (int, bool) { return 0, false },
		func(int) bool { return false },
		func(d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
		func() time.Time { return now },
	)
	if err != nil {
		t.Fatalf("expected halved batch to succeed, got error: %v", err)
	}
	if created != 12 {
		t.Fatalf("created = %d, want 12", created)
	}
	wantSizes := []int{50, 25, 12}
	if len(sizes) != len(wantSizes) {
		t.Fatalf("sizes = %v, want %v", sizes, wantSizes)
	}
	for i := range wantSizes {
		if sizes[i] != wantSizes[i] {
			t.Fatalf("sizes[%d] = %d, want %d (all: %v)", i, sizes[i], wantSizes[i], sizes)
		}
	}
	if len(sleeps) != 0 {
		t.Fatalf("sleeps = %v, want none when shrinking slow bad-file 429", sleeps)
	}
}

func TestExecuteBatchCreateWithRetrySlowFloodStopsWhenTooSmallToShrink(t *testing.T) {
	var sizes []int
	var sleeps []time.Duration
	now := time.Unix(1000, 0)

	created, err := executeBatchCreateWithRetry(
		context.Background(),
		"test_set",
		50,
		true,
		func(count int) error {
			sizes = append(sizes, count)
			now = now.Add(8200 * time.Millisecond)
			return stubFloodError{retryAfter: 8}
		},
		func() (int, bool) { return 0, false },
		func(int) bool { return false },
		func(d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
		func() time.Time { return now },
	)
	if err == nil {
		t.Fatal("expected error when bad sticker sits at index 0")
	}
	if created != 0 {
		t.Fatalf("created = %d, want 0", created)
	}
	wantSizes := []int{50, 25, 12, 6}
	if len(sizes) != len(wantSizes) {
		t.Fatalf("sizes = %v, want %v", sizes, wantSizes)
	}
	if len(sleeps) != 0 {
		t.Fatalf("sleeps = %v, want none for slow bad-file shrink chain", sleeps)
	}
}

func TestExecuteBatchCreateWithRetryFloodAlreadyCreated(t *testing.T) {
	createCalls := 0
	var sleeps []time.Duration

	created, err := executeBatchCreateWithRetry(
		context.Background(),
		"test_set",
		50,
		true,
		func(int) error {
			createCalls++
			return stubFloodError{retryAfter: 8}
		},
		func() (int, bool) { return 50, true },
		func(int) bool {
			t.Fatal("reconcileFn should not be called when immediate flood lookup already succeeded")
			return false
		},
		func(d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
		time.Now,
	)
	if err != nil {
		t.Fatalf("expected existing set to be treated as success, got: %v", err)
	}
	if created != 50 || createCalls != 1 || len(sleeps) != 0 {
		t.Fatalf("created=%d createCalls=%d sleeps=%v", created, createCalls, sleeps)
	}
}

func TestExecuteBatchCreateWithRetryFloodAppearsDuringWait(t *testing.T) {
	createCalls := 0
	lookupCalls := 0
	var sleeps []time.Duration
	now := time.Unix(1000, 0)

	created, err := executeBatchCreateWithRetry(
		context.Background(),
		"test_set",
		50,
		true,
		func(int) error {
			createCalls++
			now = now.Add(200 * time.Millisecond)
			return stubFloodError{retryAfter: 8}
		},
		func() (int, bool) {
			lookupCalls++
			if lookupCalls == 1 {
				return 0, false
			}
			return 50, true
		},
		func(int) bool { return false },
		func(d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
		func() time.Time { return now },
	)
	if err != nil {
		t.Fatalf("expected set appearing during flood wait to succeed, got: %v", err)
	}
	if created != 50 || createCalls != 1 || len(sleeps) != 1 || sleeps[0] != 8*time.Second {
		t.Fatalf("created=%d createCalls=%d sleeps=%v", created, createCalls, sleeps)
	}
}

func TestExecuteBatchCreateWithRetryFloodPartialSetStops(t *testing.T) {
	createCalls := 0
	var sleeps []time.Duration

	created, err := executeBatchCreateWithRetry(
		context.Background(),
		"test_set",
		50,
		true,
		func(int) error {
			createCalls++
			return stubFloodError{retryAfter: 8}
		},
		func() (int, bool) { return 12, true },
		func(int) bool { return false },
		func(d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
		time.Now,
	)
	if err == nil {
		t.Fatal("expected error when partial set exists after 429")
	}
	if created != 12 || createCalls != 1 || len(sleeps) != 0 {
		t.Fatalf("created=%d createCalls=%d sleeps=%v", created, createCalls, sleeps)
	}
}

func TestExecuteBatchCreateWithRetryNonRetryableFailsFast(t *testing.T) {
	createCalls := 0
	boom := errors.New("telegram: Bad Request: STICKER_PNG_DIMENSIONS (400)")
	created, err := executeBatchCreateWithRetry(
		context.Background(),
		"test_set",
		10,
		true,
		func(int) error {
			createCalls++
			return boom
		},
		func() (int, bool) { return 0, false },
		func(int) bool { return false },
		func(d time.Duration) error {
			t.Fatalf("unexpected sleep %s on non-retryable error", d)
			return nil
		},
		time.Now,
	)
	if !errors.Is(err, boom) || created != 0 || createCalls != 1 {
		t.Fatalf("created=%d createCalls=%d err=%v", created, createCalls, err)
	}
}

func TestRunConcurrentStickerCommitsParallelAndCollectsSortedFailures(t *testing.T) {
	indices := []int{12, 13, 14, 15, 16, 17, 18, 19, 20, 21}
	var active int32
	var maxActive int32
	var progressMu sync.Mutex
	var progress []int

	committed, failed, _, count, fatalErr := runConcurrentStickerCommits(
		context.Background(),
		indices,
		3,
		0,
		newCloneRateCoordinator(),
		func(index int) (time.Duration, error) {
			cur := atomic.AddInt32(&active, 1)
			for {
				prev := atomic.LoadInt32(&maxActive)
				if cur <= prev || atomic.CompareAndSwapInt32(&maxActive, prev, cur) {
					break
				}
			}
			time.Sleep(15 * time.Millisecond)
			atomic.AddInt32(&active, -1)
			if index == 17 || index == 14 {
				return 200 * time.Millisecond, errors.New("source unavailable")
			}
			return 200 * time.Millisecond, nil
		},
		func(done int) {
			progressMu.Lock()
			progress = append(progress, done)
			progressMu.Unlock()
		},
		func(time.Duration) error { return nil },
	)

	if fatalErr != nil {
		t.Fatalf("unexpected fatalErr: %v", fatalErr)
	}
	if committed != 8 || count != 10 {
		t.Fatalf("committed=%d count=%d, want 8 and 10", committed, count)
	}
	if len(failed) != 2 || failed[0] != 14 || failed[1] != 17 {
		t.Fatalf("failed = %v, want [14 17]", failed)
	}
	if atomic.LoadInt32(&maxActive) < 2 {
		t.Fatalf("maxActive = %d, expected concurrent execution >= 2", maxActive)
	}
	if len(progress) != 10 {
		t.Fatalf("progress updates = %d, want 10", len(progress))
	}
}

func TestClonePartialSummaryAndConcurrencyConfig(t *testing.T) {
	summary := clonePartialSummaryText(117, 120, []int{98, 18, 50})
	if !strings.Contains(summary, "117/120") || !strings.Contains(summary, "#18, #50, #98") {
		t.Fatalf("unexpected partial summary: %q", summary)
	}

	t.Setenv("MSB_CLONE_CONCURRENCY", "")
	if got := cloneAddConcurrency(); got != 1 {
		t.Fatalf("default concurrency = %d, want 1", got)
	}
	t.Setenv("MSB_CLONE_CONCURRENCY", "2")
	if got := cloneAddConcurrency(); got != 2 {
		t.Fatalf("concurrency=2 got %d", got)
	}
	t.Setenv("MSB_CLONE_CONCURRENCY", "0")
	if got := cloneAddConcurrency(); got != 1 {
		t.Fatalf("concurrency=0 clamped to %d, want 1", got)
	}
	t.Setenv("MSB_CLONE_CONCURRENCY", "20")
	if got := cloneAddConcurrency(); got != maxCloneAddConcurrency {
		t.Fatalf("concurrency=20 clamped to %d, want %d", got, maxCloneAddConcurrency)
	}

	if !isSlowBadFileFlood(8*time.Second, 8) {
		t.Fatal("8s elapsed with retryAfter=8 should be classified as slow bad-file 429")
	}
	if isSlowBadFileFlood(11*time.Second, 1) {
		t.Fatal("queued retryAfter=1 should not be misclassified as slow bad-file 429")
	}
	if isSlowBadFileFlood(300*time.Millisecond, 8) {
		t.Fatal("fast retryAfter=8 should be treated as a real rate limit, not bad-file 429")
	}
}

func TestShouldSkipMediaPreparationAndHeartbeatText(t *testing.T) {
	if !shouldSkipMediaPreparation("clone") {
		t.Fatal("clone should skip media preparation and conversion waits")
	}
	for _, cmd := range []string{"import", "create", "manage", ""} {
		if shouldSkipMediaPreparation(cmd) {
			t.Fatalf("command %q should not skip media preparation", cmd)
		}
	}

	cloneText := uploadHeartbeatText(true, 50, 120, 6*time.Second)
	if !strings.Contains(cloneText, "克隆中") || !strings.Contains(cloneText, "50 of 120") {
		t.Fatalf("unexpected clone heartbeat text: %q", cloneText)
	}
	uploadText := uploadHeartbeatText(false, 40, 40, 3*time.Second)
	if !strings.Contains(uploadText, "上传中") || strings.Contains(uploadText, "上傳") {
		t.Fatalf("upload heartbeat should use simplified Chinese: %q", uploadText)
	}
}
