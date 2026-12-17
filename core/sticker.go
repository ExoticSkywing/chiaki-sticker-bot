package core

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
	"github.com/star-39/moe-sticker-bot/pkg/msbimport"
	tele "gopkg.in/telebot.v3"
)

var errNoStickerAvailable = errors.New("no sticker available")

const (
	telegramStickerAPIAttempts  = 3
	maxCustomEmojiPerStickerSet = 200
	maxTelegramFloodWaitSeconds = 120

	stickerAddBaseInterval      = 150 * time.Millisecond
	stickerAddFloodBaseInterval = 1 * time.Second
	stickerAddFloodMaxInterval  = 5 * time.Second
	stickerAddRecoveryStreak    = 5

	defaultCloneAddConcurrency      = 1
	maxCloneAddConcurrency          = 5
	cloneWorkerStagger              = 80 * time.Millisecond
	slowBadFileFloodThreshold       = 5 * time.Second
	minSlowBadFileRetryAfterSeconds = 5
	minAdaptiveBatchSize            = 5
	maxAdaptiveBatchAttempts        = 5
)

func isSlowBadFileFlood(elapsed time.Duration, retryAfter int) bool {
	return elapsed >= slowBadFileFloodThreshold && retryAfter >= minSlowBadFileRetryAfterSeconds
}

func cloneAddConcurrency() int {
	raw := strings.TrimSpace(os.Getenv("MSB_CLONE_CONCURRENCY"))
	if raw == "" {
		return defaultCloneAddConcurrency
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 1
	}
	if n > maxCloneAddConcurrency {
		return maxCloneAddConcurrency
	}
	return n
}

type stickerCommitPacer struct {
	baseInterval  time.Duration
	floodBase     time.Duration
	maxInterval   time.Duration
	recoveryAfter int

	minInterval time.Duration
	cleanStreak int
}

func newStickerCommitPacer() *stickerCommitPacer {
	return &stickerCommitPacer{
		baseInterval:  stickerAddBaseInterval,
		floodBase:     stickerAddFloodBaseInterval,
		maxInterval:   stickerAddFloodMaxInterval,
		recoveryAfter: stickerAddRecoveryStreak,
		minInterval:   stickerAddBaseInterval,
	}
}

// paceDelay returns only the remaining wait needed to honor minInterval, so
// slower Telegram RPCs do not pay an extra fixed sleep on top of network RTT.
func (p *stickerCommitPacer) paceDelay(elapsed time.Duration) time.Duration {
	if elapsed >= p.minInterval {
		return 0
	}
	return p.minInterval - elapsed
}

func (p *stickerCommitPacer) onSuccess() {
	p.cleanStreak++
	if p.minInterval <= p.baseInterval || p.cleanStreak < p.recoveryAfter {
		return
	}
	p.cleanStreak = 0
	p.minInterval /= 2
	if p.minInterval < p.baseInterval {
		p.minInterval = p.baseInterval
	}
}

func (p *stickerCommitPacer) onFlood() {
	p.cleanStreak = 0
	next := p.minInterval * 2
	if next < p.floodBase {
		next = p.floodBase
	}
	if next > p.maxInterval {
		next = p.maxInterval
	}
	p.minInterval = next
}

func floodWaitDuration(retryAfter int, extra time.Duration) time.Duration {
	sleepSec := retryAfter
	if sleepSec < 1 {
		sleepSec = 1
	}
	if sleepSec > maxTelegramFloodWaitSeconds {
		sleepSec = maxTelegramFloodWaitSeconds
	}
	return time.Duration(sleepSec)*time.Second + extra
}

func shouldSkipMediaPreparation(command string) bool {
	return command == "clone"
}

type batchCommitResult struct {
	committed     int
	errorCount    int
	failedIndices []int // 1-based positions across the overall sticker list
}

type cloneRateCoordinator struct {
	mu            sync.Mutex
	cooldownUntil time.Time
	pacer         *stickerCommitPacer
	nowFn         func() time.Time
}

func newCloneRateCoordinator() *cloneRateCoordinator {
	return &cloneRateCoordinator{
		pacer: newStickerCommitPacer(),
		nowFn: time.Now,
	}
}

func (rc *cloneRateCoordinator) now() time.Time {
	if rc.nowFn != nil {
		return rc.nowFn()
	}
	return time.Now()
}

func (rc *cloneRateCoordinator) waitCooldown(ctx context.Context, sleepFn func(time.Duration) error) error {
	rc.mu.Lock()
	remaining := rc.cooldownUntil.Sub(rc.now())
	rc.mu.Unlock()
	if remaining <= 0 {
		return nil
	}
	return sleepFn(remaining)
}

func (rc *cloneRateCoordinator) onRealFlood(retryAfter int) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	until := rc.now().Add(floodWaitDuration(retryAfter, time.Second))
	if until.After(rc.cooldownUntil) {
		rc.cooldownUntil = until
	}
	rc.pacer.onFlood()
}

func (rc *cloneRateCoordinator) onSuccess() {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.pacer.onSuccess()
}

func (rc *cloneRateCoordinator) paceDelay(elapsed time.Duration) time.Duration {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.pacer.paceDelay(elapsed)
}

func clonePartialSummaryText(committed int, total int, failedIndices []int) string {
	sorted := append([]int(nil), failedIndices...)
	sort.Ints(sorted)
	const maxListed = 20
	parts := make([]string, 0, len(sorted))
	for i, pos := range sorted {
		if i >= maxListed {
			parts = append(parts, fmt.Sprintf("... 等共 %d 张", len(sorted)))
			break
		}
		parts = append(parts, fmt.Sprintf("#%d", pos))
	}
	listed := strings.Join(parts, ", ")
	return fmt.Sprintf("已完成克隆（%d/%d 张）。以下序号因源贴纸在 Telegram 服务端暂时不可用或添加失败已跳过：%s\n"+
		"Clone completed (%d/%d). Skipped unavailable stickers: %s",
		committed, total, listed, committed, total, listed)
}

//TODO: Shrink oversized function.

// Final stage of automated sticker submission.
// Automated means all emojis are same.
func submitStickerSetAuto(createSet bool, c tele.Context) error {
	ud := udFromCtx(c)
	pText, teleMsg, _ := sendProcessStarted(ud, c, "Waiting...")
	// One editor for the whole submission so every phase shares a single throttle
	// budget on the same message.
	pe := newProgressEditor(pText, teleMsg, c)
	defer pe.close()
	skipPrep := shouldSkipMediaPreparation(ud.command)
	if !skipPrep {
		if err := waitImportPreparation(ud, pe); err != nil {
			return err
		}
	}
	if err := sessionContextErr(ud); err != nil {
		return err
	}

	if len(ud.stickerData.stickers) == 0 {
		log.Error("No sticker to commit!")
		return errNoStickerAvailable
	}

	log.Debugln("stickerData summary:")
	log.Debugln(ud.stickerData)
	errorCount := 0
	flCount := &ud.stickerData.flCount
	ssName := ud.stickerData.id
	ssTitle := ud.stickerData.title
	ssType := ud.stickerData.stickerSetType

	// Set emojis and keywords in batch. Telegram-cloned stickers already carry
	// their source emoji, so only generated/imported media uses the shared one.
	for _, s := range ud.stickerData.stickers {
		if ud.command != "clone" {
			s.emojis = ud.stickerData.emojis
		}
		s.keywords = MSB_DEFAULT_STICKER_KEYWORDS
	}

	// Surface conversion progress. The sf.wg.Wait() barriers inside the commit
	// path below would otherwise stay silent for minutes while animated stickers
	// transcode, making the bot look stuck on "Preparing stickers".
	// Telegram clone reuses file_id directly without downloading or converting.
	if !skipPrep {
		convTotal := len(ud.stickerData.stickers)
		for i, sf := range ud.stickerData.stickers {
			if err := sessionContextErr(ud); err != nil {
				return err
			}
			waitStickerConversionProgress(sf, i, convTotal, pe)
		}
	}

	batches := splitStickerSetBatches(ud.stickerData.stickers, createSet, ssType)
	createdPacks := make([]stickerSetPack, 0, len(batches))
	totalCommitted := 0
	var allFailedIndices []int
	for part, stickers := range batches {
		name, title := ssName, ssTitle
		if len(batches) > 1 {
			name = stickerSetPartName(ssName, part+1)
			title = stickerSetPartTitle(ssTitle, part+1, len(batches))
		}
		res, err := commitStickerSetAutoBatch(ud, createSet, stickers, part*maxCustomEmojiPerStickerSet, c, name, title, ssType, pe, flCount)
		if err != nil {
			return err
		}
		errorCount += res.errorCount
		totalCommitted += res.committed
		allFailedIndices = append(allFailedIndices, res.failedIndices...)
		if res.committed > 0 || !createSet {
			createdPacks = append(createdPacks, stickerSetPack{name: name, title: title})
		}
	}
	if ud.command == "clone" && totalCommitted == 0 {
		return fmt.Errorf("clone failed: none of the %d sticker(s) could be added", len(ud.stickerData.stickers))
	}

	// Tolerate at most 3 errors when importing sticker set.
	if ud.command == "import" && errorCount > 3 {
		return errors.New("too many errors importing")
	}

	if createSet {
		for _, pack := range createdPacks {
			if ud.command == "import" {
				insertLineS(ud.lineData.Id, ud.lineData.Link, pack.name, pack.title, true)
			}
			insertUserS(c.Sender().ID, pack.name, pack.title, time.Now().Unix())
		}
		if ud.command == "import" {
			// Only verify for import.
			// User generated sticker set might intentionally contain same stickers.
			if *flCount > 1 {
				verifyFloodedStickerSet(c, *flCount, errorCount, ud.lineData.Amount, ud.stickerData.id)
			}
		}
	}
	if ud.command == "clone" && len(allFailedIndices) > 0 {
		pe.setNow(fmt.Sprintf("Success! (%d/%d, %d skipped) /start", totalCommitted, len(ud.stickerData.stickers), len(allFailedIndices)))
		c.Send(clonePartialSummaryText(totalCommitted, len(ud.stickerData.stickers), allFailedIndices))
	} else {
		pe.setNow("Success! /start")
	}
	c.Send("如果你喜欢这个bot，可以关注我们更多有趣好玩的频道\n@nebuluxe")
	for _, pack := range createdPacks {
		sendSFromSS(c, pack.name, teleMsg)
	}
	return nil
}

type stickerSetPack struct {
	name  string
	title string
}

func splitStickerSetBatches(stickers []*StickerFile, createSet bool, ssType string) [][]*StickerFile {
	if !createSet || ssType != tele.StickerCustomEmoji || len(stickers) <= maxCustomEmojiPerStickerSet {
		return [][]*StickerFile{stickers}
	}
	var batches [][]*StickerFile
	for len(stickers) > 0 {
		end := maxCustomEmojiPerStickerSet
		if end > len(stickers) {
			end = len(stickers)
		}
		batches = append(batches, stickers[:end])
		stickers = stickers[end:]
	}
	return batches
}

func stickerSetPartName(name string, part int) string {
	if part == 1 {
		return name
	}
	suffix := "_part" + strconv.Itoa(part)
	marker := "_by_"
	index := strings.LastIndex(name, marker)
	if index == -1 {
		return name + suffix
	}
	prefix, owner := name[:index], name[index:]
	maxPrefixLength := 64 - len(suffix) - len(owner)
	if len(prefix) > maxPrefixLength {
		prefix = prefix[:maxPrefixLength]
	}
	return prefix + suffix + owner
}

func stickerSetPartTitle(title string, part int, total int) string {
	if total == 1 {
		return title
	}
	suffix := fmt.Sprintf(" (%d/%d)", part, total)
	maxTitleRunes := 128 - len([]rune(suffix))
	runes := []rune(title)
	if len(runes) > maxTitleRunes {
		runes = runes[:maxTitleRunes]
	}
	return string(runes) + suffix
}

func commitStickerSetAutoBatch(ud *UserData, createSet bool, stickers []*StickerFile, offset int, c tele.Context, ssName string, ssTitle string, ssType string, pe *progressEditor, flCount *int) (batchCommitResult, error) {
	commitStart := time.Now()
	startFloods := *flCount
	isClone := ud.command == "clone"
	batchCreateSuccess := false
	batchCount := 0
	var batchDur time.Duration
	res := batchCommitResult{}
	setCreated := !createSet

	if createSet {
		initialBatch := batchCreateExpectedCount(len(stickers))
		batchStart := time.Now()
		stopHeartbeat := startUploadHeartbeat(isClone, initialBatch, len(stickers), pe)
		createdCount, err := createStickerSetBatch(ud.ctx, stickers, c, ssName, ssTitle, ssType, isClone)
		stopHeartbeat()
		batchDur = time.Since(batchStart)
		if err != nil {
			log.Warnln("sticker.go: Error batch create:", sanitizeErrorText(err))
			existingCount, exists := existingStickerSetCount(c, ssName)
			if exists && createdCount > 0 && existingCount >= createdCount {
				batchCreateSuccess = true
				batchCount = existingCount
			} else if exists && existingCount >= initialBatch {
				batchCreateSuccess = true
				batchCount = existingCount
			} else if exists && existingCount > 0 {
				if err := deleteStickerSet(c, ssName); err != nil {
					return res, fmt.Errorf("batch create partially created sticker set %s with %d/%d stickers, and cleanup failed: %w", ssName, existingCount, initialBatch, err)
				}
			}
		} else {
			batchCreateSuccess = true
			batchCount = createdCount
		}
		if batchCreateSuccess {
			setCreated = true
			res.committed = batchCount
			if batchCount < len(stickers) {
				pe.set(progressBarText(offset+batchCount, len(ud.stickerData.stickers)))
			}
		}
	}

	singleCount := 0
	var singleDur time.Duration
	startIndex := 0
	if batchCreateSuccess {
		startIndex = batchCount
	}

	// Ensure the sticker set exists before launching concurrent clone workers.
	// In clone mode, if leading stickers are unavailable on Telegram's side,
	// skip them and create the set with the first healthy sticker.
	for createSet && !setCreated && startIndex < len(stickers) {
		if err := sessionContextErr(ud); err != nil {
			return res, err
		}
		sf := stickers[startIndex]
		pe.set(progressBarText(offset+startIndex+1, len(ud.stickerData.stickers)))
		if err := createStickerSet(false, sf, c, ssName, ssTitle, ssType); err != nil {
			if isClone && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
				log.Warnf("clone: failed creating set with leading sticker #%d, skipping: %s", offset+startIndex+1, sanitizeErrorText(err))
				res.errorCount++
				res.failedIndices = append(res.failedIndices, offset+startIndex+1)
				startIndex++
				continue
			}
			return res, err
		}
		setCreated = true
		res.committed++
		startIndex++
	}

	remainingIndices := make([]int, 0, len(stickers)-startIndex)
	for index := startIndex; index < len(stickers); index++ {
		remainingIndices = append(remainingIndices, index)
	}

	concurrency := 1
	if isClone && len(remainingIndices) > 1 {
		concurrency = cloneAddConcurrency()
	}

	if concurrency > 1 {
		coordinator := newCloneRateCoordinator()
		var flMu sync.Mutex
		var warnOnce sync.Once
		baseDone := startIndex

		committed, failedLocal, dur, count, fatalErr := runConcurrentStickerCommits(
			ud.ctx,
			remainingIndices,
			concurrency,
			cloneWorkerStagger,
			coordinator,
			func(index int) (time.Duration, error) {
				sf := stickers[index]
				singleStart := time.Now()
				err := commitSingleticker(ud.ctx, offset+index, false, sf, c, ud.stickerData, ssName, ssType, singleCommitHooks{
					expectedCount: 0, // Never use count-based reconciliation with concurrent adders.
					recordFlood: func(retryAfter int, slow bool) int {
						flMu.Lock()
						*flCount += 1
						cnt := *flCount
						flMu.Unlock()
						if !slow {
							coordinator.onRealFlood(retryAfter)
						}
						return cnt
					},
					sendFloodWarn: func() {
						warnOnce.Do(func() { sendFLWarning(c) })
					},
				})
				return time.Since(singleStart), err
			},
			func(processed int) {
				pe.set(progressBarText(offset+baseDone+processed, len(ud.stickerData.stickers)))
			},
			func(d time.Duration) error {
				return sleepWithContext(ud.ctx, d)
			},
		)
		res.committed += committed
		res.errorCount += len(failedLocal)
		for _, idx := range failedLocal {
			res.failedIndices = append(res.failedIndices, offset+idx+1)
		}
		sort.Ints(res.failedIndices)
		singleDur += dur
		singleCount += count
		if fatalErr != nil {
			return res, fatalErr
		}
	} else {
		pacer := newStickerCommitPacer()
		for posInRemaining, index := range remainingIndices {
			if err := sessionContextErr(ud); err != nil {
				return res, err
			}
			sf := stickers[index]
			pe.set(progressBarText(offset+index+1, len(ud.stickerData.stickers)))
			realFloodHit := false
			expectedCount := 0
			if createSet {
				expectedCount = res.committed + 1
			}
			singleStart := time.Now()
			err := commitSingleticker(ud.ctx, offset+index, false, sf, c, ud.stickerData, ssName, ssType, singleCommitHooks{
				expectedCount: expectedCount,
				recordFlood: func(retryAfter int, slow bool) int {
					*flCount += 1
					if !slow {
						realFloodHit = true
					}
					return *flCount
				},
				sendFloodWarn: func() {
					sendFLWarning(c)
				},
			})
			callElapsed := time.Since(singleStart)
			singleDur += callElapsed
			singleCount++

			if err != nil {
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					return res, err
				}
				log.Warnln("execAutoCommit: a sticker failed to add.", sanitizeErrorText(err))
				if !isClone {
					sendOneStickerFailedToAdd(c, offset+index, err)
				}
				res.errorCount++
				res.failedIndices = append(res.failedIndices, offset+index+1)
			} else {
				res.committed++
			}

			if realFloodHit {
				pacer.onFlood()
			} else if err == nil {
				pacer.onSuccess()
			}

			if posInRemaining+1 < len(remainingIndices) {
				if delay := pacer.paceDelay(callElapsed); delay > 0 {
					if sleepErr := sleepWithContext(ud.ctx, delay); sleepErr != nil {
						return res, sleepErr
					}
				}
			}
		}
	}

	var avgSingle time.Duration
	if singleCount > 0 {
		avgSingle = singleDur / time.Duration(singleCount)
	}
	log.WithFields(log.Fields{
		"command":      ud.command,
		"set":          ssName,
		"total":        len(stickers),
		"committed":    res.committed,
		"batchCount":   batchCount,
		"batchSuccess": batchCreateSuccess,
		"batchDur":     batchDur.Truncate(time.Millisecond),
		"concurrency":  concurrency,
		"singleCount":  singleCount,
		"singleDur":    singleDur.Truncate(time.Millisecond),
		"avgSingleDur": avgSingle.Truncate(time.Millisecond),
		"floods":       *flCount - startFloods,
		"errors":       res.errorCount,
		"totalDur":     time.Since(commitStart).Truncate(time.Millisecond),
	}).Info("Sticker set commit summary.")

	return res, nil
}

func runConcurrentStickerCommits(
	ctx context.Context,
	indices []int,
	concurrency int,
	stagger time.Duration,
	coordinator *cloneRateCoordinator,
	commitFn func(index int) (time.Duration, error),
	onProgress func(processed int),
	sleepFn func(time.Duration) error,
) (committed int, failedIndices []int, singleDur time.Duration, singleCount int, fatalErr error) {
	if concurrency < 1 {
		concurrency = 1
	}
	if concurrency > len(indices) {
		concurrency = len(indices)
	}
	if coordinator == nil {
		coordinator = newCloneRateCoordinator()
	}

	jobs := make(chan int, len(indices))
	for _, idx := range indices {
		jobs <- idx
	}
	close(jobs)

	var statsMu sync.Mutex
	processed := 0
	var wg sync.WaitGroup

	for w := 0; w < concurrency; w++ {
		workerID := w
		wg.Add(1)
		go func() {
			defer wg.Done()
			if workerID > 0 && stagger > 0 {
				if err := sleepFn(time.Duration(workerID) * stagger); err != nil {
					statsMu.Lock()
					if fatalErr == nil {
						fatalErr = err
					}
					statsMu.Unlock()
					return
				}
			}
			for index := range jobs {
				if ctx != nil {
					if err := ctx.Err(); err != nil {
						statsMu.Lock()
						if fatalErr == nil {
							fatalErr = err
						}
						statsMu.Unlock()
						return
					}
				}
				statsMu.Lock()
				hasFatal := fatalErr != nil
				statsMu.Unlock()
				if hasFatal {
					return
				}

				if err := coordinator.waitCooldown(ctx, sleepFn); err != nil {
					statsMu.Lock()
					if fatalErr == nil {
						fatalErr = err
					}
					statsMu.Unlock()
					return
				}

				elapsed, err := commitFn(index)
				isFatal := errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)

				statsMu.Lock()
				singleDur += elapsed
				singleCount++
				processed++
				curProcessed := processed
				if isFatal {
					if fatalErr == nil {
						fatalErr = err
					}
				} else if err != nil {
					failedIndices = append(failedIndices, index)
				} else {
					committed++
				}
				statsMu.Unlock()

				if onProgress != nil {
					onProgress(curProcessed)
				}
				if isFatal {
					return
				}
				if err == nil {
					coordinator.onSuccess()
				}
				if delay := coordinator.paceDelay(elapsed); delay > 0 {
					if sleepErr := sleepFn(delay); sleepErr != nil {
						statsMu.Lock()
						if fatalErr == nil {
							fatalErr = sleepErr
						}
						statsMu.Unlock()
						return
					}
				}
			}
		}()
	}

	wg.Wait()
	sort.Ints(failedIndices)
	return committed, failedIndices, singleDur, singleCount, fatalErr
}

func uploadHeartbeatText(isClone bool, batchCount int, total int, elapsed time.Duration) string {
	action := "Uploading to Telegram / 上传中..."
	if isClone {
		action = "Cloning to Telegram / 克隆中..."
	}
	elapsed = elapsed.Truncate(time.Second)
	if total > batchCount && batchCount > 0 {
		return fmt.Sprintf("<code>%s\n       batch %d of %d stickers, %s elapsed</code>",
			action, batchCount, total, elapsed)
	}
	return fmt.Sprintf("<code>%s\n       %d stickers, %s elapsed</code>",
		action, total, elapsed)
}

// createStickerSetBatch uploads up to 50 files in a single API call and may retry
// it, with no intermediate signal of its own. Without a heartbeat the message sits
// on the last conversion count for minutes and reads as stuck.
func startUploadHeartbeat(isClone bool, batchCount int, total int, pe *progressEditor) func() {
	done := make(chan struct{})
	var stopOnce sync.Once
	var wg sync.WaitGroup
	started := time.Now()
	pe.set(uploadHeartbeatText(isClone, batchCount, total, 0))
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(progressEditInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				pe.set(uploadHeartbeatText(isClone, batchCount, total, time.Since(started)))
			}
		}
	}()
	return func() {
		stopOnce.Do(func() {
			close(done)
			wg.Wait()
		})
	}
}

func sessionContextErr(ud *UserData) error {
	if ud == nil || ud.ctx == nil {
		return nil
	}
	return ud.ctx.Err()
}

func waitStickerConversionProgress(sf *StickerFile, index int, total int, pe *progressEditor) {
	done := make(chan struct{})
	go func() {
		sf.wg.Wait()
		close(done)
	}()

	// Tick faster than the edit throttle so per-sticker status changes (queue
	// position, compression retries) are picked up as soon as the window opens.
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-done:
			doneCount := index + 1
			if doneCount == total {
				// Terminal count: must land, or the message keeps a stale number.
				pe.setNow(conversionProgressText(doneCount, total, ""))
			} else {
				pe.set(conversionProgressText(doneCount, total, ""))
			}
			return
		case <-ticker.C:
			pe.set(conversionProgressText(index, total, sf.conversionStatus.Message()))
		}
	}
}

func conversionProgressText(done int, total int, status string) string {
	prog := "<code>Converting / 转换中...\n       " + strconv.Itoa(done) + " of " + strconv.Itoa(total)
	if status != "" {
		prog += "\nSticker " + strconv.Itoa(done+1) + " " + status
	}
	return prog + "</code>"
}

// Only fatal error should be returned.
func submitStickerManual(createSet bool, pos int, emojis []string, keywords []string, c tele.Context) error {
	ud := udFromCtx(c)
	var err error
	name := ud.stickerData.id
	title := ud.stickerData.title
	ssType := ud.stickerData.stickerSetType

	if len(ud.stickerData.stickers) == 0 {
		log.Error("No sticker to commit!!")
		return errNoStickerAvailable
	}
	if pos < 0 || pos >= len(ud.stickerData.stickers) {
		log.Errorf("No sticker to commit at pos %d, total %d", pos, len(ud.stickerData.stickers))
		return errNoStickerAvailable
	}

	sf := ud.stickerData.stickers[pos]
	sf.emojis = emojis
	sf.keywords = keywords

	//Do not submit to goroutine when creating sticker set.
	if createSet && pos == 0 {
		defer close(ud.commitChans[pos])
		err = createStickerSet(false, sf, c, name, title, ssType)
		if err != nil {
			log.Errorln("create failed. ", err)
			return err
		} else {
			ud.stickerData.cAmount += 1
		}
		if ud.stickerData.lAmount == 1 {
			return finalizeSubmitStickerManual(c, createSet, ud)
		}
	} else {
		go func() {
			//wait for the previous commit to be done.
			if pos > 0 {
				<-ud.commitChans[pos-1]
			}

			start := time.Now()
			err = commitSingleticker(ud.ctx, pos, false, sf, c, ud.stickerData, name, ssType, singleCommitHooks{
				recordFlood: func(retryAfter int, slow bool) int {
					ud.stickerData.flCount += 1
					return ud.stickerData.flCount
				},
				sendFloodWarn: func() {
					sendFLWarning(c)
				},
			})
			if err != nil {
				sendOneStickerFailedToAdd(c, pos, err)
				log.Warnln("execEmojiAssign: a sticker failed to add: ", err)
			} else {
				ud.stickerData.cAmount += 1
				if remaining := stickerAddBaseInterval - time.Since(start); remaining > 0 {
					_ = sleepWithContext(ud.ctx, remaining)
				}
			}

			if pos+1 == ud.stickerData.lAmount {
				finalizeSubmitStickerManual(c, createSet, ud)
			}
			close(ud.commitChans[pos])
		}()
	}
	return nil
}

func finalizeSubmitStickerManual(c tele.Context, createSet bool, ud *UserData) error {
	if createSet {
		if ud.command == "import" {
			insertLineS(ud.lineData.Id, ud.lineData.Link, ud.stickerData.id, ud.stickerData.title, false)
		}
		insertUserS(c.Sender().ID, ud.stickerData.id, ud.stickerData.title, time.Now().Unix())
	}
	sendExecEmojiAssignFinished(c)
	// c.Send("Success! /start")
	sendSFromSS(c, ud.stickerData.id, nil)
	endSession(c)
	return nil
}

// safeModeInput returns the best file to re-encode for safe mode.
// Prefer the original source so transparent APNG/PNG inputs keep their alpha
// instead of relying on ffmpeg to decode alpha from an already-encoded WebM.
// TGS still needs the converted file because ffmpeg cannot read it directly.
func safeModeInput(sf *StickerFile) string {
	if sf.oPath != "" && !strings.EqualFold(filepath.Ext(sf.oPath), ".tgs") {
		return sf.oPath
	}
	return sf.cPath
}

func validateStickerInput(sf *StickerFile, file string) error {
	if sf.cError != nil {
		return sf.cError
	}
	if sf.fileID != "" {
		return nil
	}
	if file == "" {
		return errors.New("converted sticker file path is empty")
	}
	if _, err := os.Stat(file); err != nil {
		return err
	}
	return nil
}

func isTelegramTemporaryServerError(err error) bool {
	if err == nil {
		return false
	}
	errText := strings.ToLower(err.Error())
	return strings.Contains(errText, "gateway timeout") ||
		strings.Contains(errText, "bad gateway") ||
		strings.Contains(errText, "service unavailable") ||
		strings.Contains(errText, "(502)") ||
		strings.Contains(errText, "(503)") ||
		strings.Contains(errText, "(504)")
}

// Telegram may briefly return STICKERSET_INVALID immediately after
// createNewStickerSet succeeds, while the new set is still propagating to the
// addStickerToSet path. Treat this one response as transient; other 400s stay
// fail-fast so malformed stickers are not retried pointlessly.
func isStickerSetNotReadyError(err error) bool {
	if err == nil {
		return false
	}
	errText := strings.ToLower(err.Error())
	return strings.Contains(errText, "stickerset is invalid") ||
		strings.Contains(errText, "sticker set is invalid") ||
		strings.Contains(errText, "stickerset_invalid")
}

func isRetryableTelegramWriteError(err error) bool {
	return isTimeoutError(err) || isTelegramTemporaryServerError(err)
}

func telegramStickerRetryDelay(attempt int) time.Duration {
	return time.Duration(5+attempt*10) * time.Second
}

// sendDocumentWithRetry uploads a document, retrying on transient Telegram
// timeouts/5xx. Large whole-pack zips upload slowly from the constrained VM, so a
// single timed-out attempt should not fail the whole download.
func sendDocumentWithRetry(c tele.Context, doc *tele.Document) error {
	var lastErr error
	for i := 0; i < telegramStickerAPIAttempts; i++ {
		_, err := c.Bot().Send(c.Recipient(), doc)
		if err == nil {
			return nil
		}
		lastErr = err
		if !isRetryableTelegramWriteError(err) {
			return err
		}
		if i == telegramStickerAPIAttempts-1 {
			break
		}
		sleepTime := telegramStickerRetryDelay(i)
		log.Warnf("sendDocumentWithRetry: retryable Telegram error, sleeping %s (attempt %d/%d): %s", sleepTime, i+1, telegramStickerAPIAttempts, sanitizeErrorText(err))
		time.Sleep(sleepTime)
	}
	return fmt.Errorf("sendDocumentWithRetry: exceeded retry limit: %w", lastErr)
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if ctx == nil {
		time.Sleep(d)
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Create sticker set if needed.
func createStickerSet(safeMode bool, sf *StickerFile, c tele.Context, name string, title string, ssType string) error {
	var file string
	var isCustomEmoji bool
	if ssType == tele.StickerCustomEmoji {
		isCustomEmoji = true
	}

	sf.wg.Wait()

	if safeMode {
		var err error
		file, err = msbimport.FFToWebmSafe(safeModeInput(sf), isCustomEmoji)
		if err != nil {
			return err
		}
	} else {
		file = sf.cPath
	}
	if err := validateStickerInput(sf, file); err != nil {
		return err
	}

	log.Debugln("createStickerSet: attempting, sticker file path:", sf.cPath)

	input := tele.InputSticker{
		Emojis:   sf.emojis,
		Keywords: sf.keywords,
	}
	if sf.fileID != "" {
		input.Sticker = sf.fileID
		input.Format = sf.format
	} else {
		input.Sticker = "file://" + file
		input.Format = guessInputStickerFormat(file)
	}

	var floodErr tele.FloodError
	var lastErr error
	for i := 0; i < telegramStickerAPIAttempts; i++ {
		err := c.Bot().CreateStickerSet(c.Recipient(), []tele.InputSticker{input}, name, title, ssType)
		if err == nil {
			return nil
		}
		lastErr = err

		log.Errorf("createStickerSet error:%s for set:%s.", sanitizeErrorText(err), name)

		if errors.As(err, &floodErr) {
			sleepSec := floodErr.RetryAfter
			if sleepSec > 120 {
				log.Warnf("createStickerSet: RA=%ds too long, capping at 120s.", sleepSec)
				sleepSec = 120
			}
			log.Warnf("createStickerSet: flood limit, sleeping %ds (attempt %d/%d).", sleepSec, i+1, telegramStickerAPIAttempts)
			time.Sleep(time.Duration(sleepSec) * time.Second)
			continue
		} else if isRetryableTelegramWriteError(err) {
			sleepTime := telegramStickerRetryDelay(i)
			log.Warnf("createStickerSet: retryable Telegram error, sleeping %s (attempt %d/%d): %s", sleepTime, i+1, telegramStickerAPIAttempts, sanitizeErrorText(err))
			time.Sleep(sleepTime)
			continue
		} else if strings.Contains(strings.ToLower(err.Error()), "video_long") {
			if safeMode {
				log.Error("safe mode DID NOT resolve video_long problem.")
				return err
			}
			log.Warnln("returned video_long, attempting safe mode.")
			return createStickerSet(true, sf, c, name, title, ssType)
		} else if reconcileOccupiedBatchCreate(c, err, name, 1) {
			log.Warnln("createStickerSet returned SHORTNAME_OCCUPY_FAILED, but sticker set exists; treating create as success.")
			return nil
		} else {
			return err
		}
	}
	return fmt.Errorf("createStickerSet: exceeded retry limit: %w", lastErr)
}

func reconcileOccupiedBatchCreate(c tele.Context, createErr error, name string, stickerCount int) bool {
	if createErr == nil || !strings.Contains(strings.ToLower(createErr.Error()), "shortname_occupy_failed") {
		return false
	}
	return reconcileCreatedStickerSet(c, name, stickerCount)
}

func reconcileCreatedStickerSet(c tele.Context, name string, stickerCount int) bool {
	return reconcileCreatedStickerSetCtx(context.Background(), c, name, stickerCount)
}

func reconcileCreatedStickerSetCtx(ctx context.Context, c tele.Context, name string, stickerCount int) bool {
	if stickerCount <= 0 {
		return false
	}

	expectedCount := batchCreateExpectedCount(stickerCount)

	for i := 0; i < 5; i++ {
		if ctx != nil && ctx.Err() != nil {
			return false
		}
		gotCount, ok := existingStickerSetCount(c, name)
		if ok {
			if gotCount >= expectedCount {
				log.Warnf("reconcileCreatedStickerSet: found existing set:%s with %d stickers, expected at least %d.", name, gotCount, expectedCount)
				return true
			}
			log.Warnf("reconcileCreatedStickerSet: found existing set:%s, but sticker count is %d, expected at least %d.", name, gotCount, expectedCount)
			return false
		}
		if i < 4 {
			if err := sleepWithContext(ctx, 2*time.Second); err != nil {
				return false
			}
		}
	}

	return false
}

func existingStickerSetCount(c tele.Context, name string) (int, bool) {
	ss, err := c.Bot().StickerSet(name)
	if err == nil {
		return len(ss.Stickers), true
	}
	if isRetryableTelegramWriteError(err) {
		log.Warnf("existingStickerSetCount: StickerSet lookup failed, retrying: %s", sanitizeErrorText(err))
	}
	return 0, false
}

func batchCreateExpectedCount(stickerCount int) int {
	if stickerCount > 50 {
		return 50
	}
	return stickerCount
}

func deleteStickerSet(c tele.Context, name string) error {
	var lastErr error
	for i := 0; i < telegramStickerAPIAttempts; i++ {
		_, err := c.Bot().Raw("deleteStickerSet", map[string]string{"name": name})
		if err == nil {
			log.Warnf("deleteStickerSet: deleted partial sticker set:%s.", name)
			return nil
		}
		lastErr = err
		if !isRetryableTelegramWriteError(err) {
			return err
		}
		if i == telegramStickerAPIAttempts-1 {
			break
		}
		sleepTime := telegramStickerRetryDelay(i)
		log.Warnf("deleteStickerSet: retryable Telegram error, sleeping %s (attempt %d/%d): %s", sleepTime, i+1, telegramStickerAPIAttempts, sanitizeErrorText(err))
		time.Sleep(sleepTime)
	}
	return fmt.Errorf("deleteStickerSet: exceeded retry limit: %w", lastErr)
}

// Create sticker set with multiple StickerFile.
// API 7.2 feature, consider it experimental.
// If it still fails after retry (and optional adaptive shrinking for clone),
// return error and let caller try conventional way.
func createStickerSetBatch(ctx context.Context, sfs []*StickerFile, c tele.Context, name string, title string, ssType string, allowShrink bool) (int, error) {
	var inputs []tele.InputSticker
	log.Debugln("createStickerSetBatch: attempting, batch creation:", name)

	for i, sf := range sfs {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
		}
		sf.wg.Wait()
		file := sf.cPath
		if err := validateStickerInput(sf, file); err != nil {
			return 0, err
		}
		input := tele.InputSticker{
			Emojis:   sf.emojis,
			Keywords: sf.keywords,
		}
		if sf.fileID != "" {
			input.Sticker = sf.fileID
			input.Format = sf.format
		} else {
			input.Sticker = "file://" + file
			input.Format = guessInputStickerFormat(file)
		}
		inputs = append(inputs, input)

		//Up to 50 stickers.
		if i == 49 {
			break
		}
	}

	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
	}
	return executeBatchCreateWithRetry(
		ctx,
		name,
		len(inputs),
		allowShrink,
		func(count int) error {
			// telebot.CreateStickerSet mutates file:// entries into attach://
			// in place; copy per attempt so retries keep the original paths.
			attemptInputs := append([]tele.InputSticker(nil), inputs[:count]...)
			return c.Bot().CreateStickerSet(c.Recipient(), attemptInputs, name, title, ssType)
		},
		func() (int, bool) {
			return existingStickerSetCount(c, name)
		},
		func(expectedCount int) bool {
			return reconcileCreatedStickerSetCtx(ctx, c, name, expectedCount)
		},
		func(d time.Duration) error {
			return sleepWithContext(ctx, d)
		},
		time.Now,
	)
}

func executeBatchCreateWithRetry(
	ctx context.Context,
	name string,
	initialCount int,
	allowShrink bool,
	createFn func(count int) error,
	lookupCountFn func() (int, bool),
	reconcileFn func(expectedCount int) bool,
	sleepFn func(time.Duration) error,
	nowFn func() time.Time,
) (int, error) {
	if initialCount <= 0 {
		return 0, errNoStickerAvailable
	}
	if nowFn == nil {
		nowFn = time.Now
	}

	var floodErr tele.FloodError
	var lastErr error
	size := initialCount
	sameSizeFloods := 0
	retryableErrs := 0

	for attempt := 0; attempt < maxAdaptiveBatchAttempts; attempt++ {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
		}

		start := nowFn()
		err := createFn(size)
		elapsed := nowFn().Sub(start)
		if err == nil {
			return size, nil
		}
		lastErr = err

		if errors.As(err, &floodErr) {
			if gotCount, ok := lookupCountFn(); ok {
				if gotCount >= size {
					log.Warnf("createStickerSetBatch: create returned 429, but set:%s already has %d/%d stickers; treating as success: %s", name, gotCount, size, sanitizeErrorText(err))
					return gotCount, nil
				}
				log.Warnf("createStickerSetBatch: create returned 429 and partial set:%s exists with %d/%d stickers: %s", name, gotCount, size, sanitizeErrorText(err))
				return gotCount, err
			}

			slowFlood := isSlowBadFileFlood(elapsed, floodErr.RetryAfter)
			// TDLib/Local Bot API returns a slow (~8-12s) 429 retry-after-8 when a
			// cloned batch includes a source file_id that is unavailable on Telegram.
			// Halving the batch isolates around bad source stickers without burning
			// repeated full-batch retries.
			if allowShrink && slowFlood {
				if size >= minAdaptiveBatchSize*2 && attempt < maxAdaptiveBatchAttempts-1 {
					nextSize := size / 2
					log.Warnf("createStickerSetBatch: slow 429 (%s) on %d stickers, shrinking batch to %d: %s", elapsed.Truncate(time.Millisecond), size, nextSize, sanitizeErrorText(err))
					size = nextSize
					sameSizeFloods = 0
					continue
				}
				break
			}

			if allowShrink && sameSizeFloods >= 1 {
				if size >= minAdaptiveBatchSize*2 && attempt < maxAdaptiveBatchAttempts-1 {
					sleepTime := floodWaitDuration(floodErr.RetryAfter, 0)
					nextSize := size / 2
					log.Warnf("createStickerSetBatch: repeated 429 on %d stickers, sleeping %s then shrinking batch to %d: %s", size, sleepTime, nextSize, sanitizeErrorText(err))
					if sleepErr := sleepFn(sleepTime); sleepErr != nil {
						return 0, sleepErr
					}
					if gotCount, ok := lookupCountFn(); ok {
						if gotCount >= size {
							return gotCount, nil
						}
						return gotCount, err
					}
					size = nextSize
					sameSizeFloods = 0
					continue
				}
				break
			}

			if (!allowShrink && sameSizeFloods >= telegramStickerAPIAttempts-1) || attempt == maxAdaptiveBatchAttempts-1 {
				break
			}
			sameSizeFloods++
			sleepTime := floodWaitDuration(floodErr.RetryAfter, 0)
			log.Warnf("createStickerSetBatch: flood limit on %d stickers, sleeping %s before retry (attempt %d/%d): %s", size, sleepTime, attempt+1, maxAdaptiveBatchAttempts, sanitizeErrorText(err))
			if sleepErr := sleepFn(sleepTime); sleepErr != nil {
				return 0, sleepErr
			}
			// Re-check once after sleeping in case the previous create finished
			// asynchronously while Telegram reported a flood limit.
			if gotCount, ok := lookupCountFn(); ok {
				if gotCount >= size {
					log.Warnf("createStickerSetBatch: set:%s appeared with %d/%d stickers during flood wait; treating as success.", name, gotCount, size)
					return gotCount, nil
				}
				log.Warnf("createStickerSetBatch: partial set:%s appeared with %d/%d stickers during flood wait.", name, gotCount, size)
				return gotCount, err
			}
			continue
		}

		if reconcileFn(size) {
			log.Warnf("createStickerSetBatch: create returned error, but set exists; treating as success: %s", sanitizeErrorText(err))
			return size, nil
		}
		if !isRetryableTelegramWriteError(err) {
			return 0, err
		}
		if retryableErrs >= telegramStickerAPIAttempts-1 || attempt == maxAdaptiveBatchAttempts-1 {
			break
		}
		sleepTime := telegramStickerRetryDelay(retryableErrs)
		retryableErrs++
		log.Warnf("createStickerSetBatch: retryable Telegram error, sleeping %s (attempt %d/%d): %s", sleepTime, retryableErrs, telegramStickerAPIAttempts, sanitizeErrorText(err))
		if sleepErr := sleepFn(sleepTime); sleepErr != nil {
			return 0, sleepErr
		}
	}
	return 0, fmt.Errorf("createStickerSetBatch: exceeded retry limit: %w", lastErr)
}

type singleCommitHooks struct {
	expectedCount int
	recordFlood   func(retryAfter int, slow bool) int
	sendFloodWarn func()
}

// Commit single sticker, retry happens inside this function.
// If all retries failed, return err.
//
// flCount counts the total flood limit for entire sticker set.
// pos is for logging only.
// effectiveRecipient returns the sticker set owner as recipient when admin
// is managing another user's set, so Telegram API calls use the correct user_id.
func effectiveRecipient(c tele.Context, sd *StickerData) tele.Recipient {
	if sd != nil && sd.ownerUID != 0 && sd.ownerUID != c.Sender().ID {
		return &tele.User{ID: sd.ownerUID}
	}
	return c.Recipient()
}

func commitSingleticker(ctx context.Context, pos int, safeMode bool, sf *StickerFile, c tele.Context, sd *StickerData, name string, ssType string, hooks singleCommitHooks) error {
	var err error
	var floodErr tele.FloodError
	var file string
	var isCustomEmoji bool
	if ssType == tele.StickerCustomEmoji {
		isCustomEmoji = true
	}
	sf.wg.Wait()

	if safeMode {
		file, err = msbimport.FFToWebmSafe(safeModeInput(sf), isCustomEmoji)
		if err != nil {
			return err
		}
	} else {
		file = sf.cPath
	}
	if err := validateStickerInput(sf, file); err != nil {
		return err
	}

	log.Debugln("commitSingleticker: attempting, sticker file path:", sf.cPath)
	emojis := sf.emojis
	isFileID := sf.fileID != ""
	slowFloodHits := 0
	// Retry loop.
	// For each sticker, retry at most 2 times, means 3 commit attempts in total.
	for i := 0; i < telegramStickerAPIAttempts; i++ {
		if ctx != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
		}
		input := tele.InputSticker{
			Emojis:   emojis,
			Keywords: sf.keywords,
		}
		if isFileID {
			input.Sticker = sf.fileID
			input.Format = sf.format
		} else {
			input.Sticker = "file://" + file
			input.Format = guessInputStickerFormat(file)
		}

		attemptStart := time.Now()
		err = c.Bot().AddSticker(effectiveRecipient(c, sd), input, name)
		attemptElapsed := time.Since(attemptStart)
		if err == nil {
			return nil
		}

		log.Errorf("commit sticker error:%s for set:%s.", sanitizeErrorText(err), name)
		if errors.As(err, &floodErr) {
			isSlowBadFile := isFileID && isSlowBadFileFlood(attemptElapsed, floodErr.RetryAfter)
			count := 0
			if hooks.recordFlood != nil {
				count = hooks.recordFlood(floodErr.RetryAfter, isSlowBadFile)
			}
			log.Warnf("commitSticker: Flood limit encountered for user:%d, set:%s, count:%d, pos:%d, retryAfter:%ds, elapsed:%s, slowBadFile:%v",
				c.Sender().ID, name, count, pos, floodErr.RetryAfter, attemptElapsed.Truncate(time.Millisecond), isSlowBadFile)
			if !isSlowBadFile && count == 2 && hooks.sendFloodWarn != nil {
				hooks.sendFloodWarn()
			}

			if hooks.expectedCount > 0 {
				if gotCount, ok := existingStickerSetCount(c, name); ok && gotCount >= hooks.expectedCount {
					log.Warnf("commitSticker: 429 returned, but set:%s already reached %d/%d stickers; treating as success.", name, gotCount, hooks.expectedCount)
					return nil
				}
			}

			if isSlowBadFile {
				slowFloodHits++
				// Two consecutive slow (>=5s) 429 responses on the same file_id
				// indicate a Telegram-side unavailable source file rather than a
				// transient rate limit; stop early instead of burning a 3rd cycle.
				if slowFloodHits >= 2 {
					log.Warnf("commitSticker: repeated slow 429 for file_id at pos:%d, treating source sticker as unavailable.", pos)
					break
				}
			}

			if i == telegramStickerAPIAttempts-1 {
				break
			}
			sleepTime := floodWaitDuration(floodErr.RetryAfter, time.Second)
			log.Warnf("commitSticker: sleeping %s due to flood limit (attempt %d/%d).", sleepTime, i+1, telegramStickerAPIAttempts)
			if sleepErr := sleepWithContext(ctx, sleepTime); sleepErr != nil {
				return sleepErr
			}
			if hooks.expectedCount > 0 {
				if gotCount, ok := existingStickerSetCount(c, name); ok && gotCount >= hooks.expectedCount {
					log.Warnf("commitSticker: set:%s reached %d/%d stickers during flood wait; treating as success.", name, gotCount, hooks.expectedCount)
					return nil
				}
			}
			continue

		} else if strings.Contains(strings.ToLower(err.Error()), "video_long") {
			// Redo with safe mode on.
			// This should happen only one time.
			// So if safe mode is on and this error still occurs, return err.
			if safeMode {
				log.Error("safe mode DID NOT resolve video_long problem.")
				return err
			}
			log.Warnln("returned video_long, attempting safe mode.")
			return commitSingleticker(ctx, pos, true, sf, c, sd, name, ssType, hooks)
		} else if strings.Contains(err.Error(), "invalid sticker emojis") {
			log.Warn("commitSticker: invalid emoji, resetting to a star emoji and retrying...")
			emojis = []string{"⭐️"}
		} else if isStickerSetNotReadyError(err) {
			if i < telegramStickerAPIAttempts-1 {
				sleepTime := time.Duration(i+1) * time.Second
				log.Warnf("commitSticker: sticker set is not ready yet, retrying after %s (attempt %d/%d)", sleepTime, i+1, telegramStickerAPIAttempts)
				if sleepErr := sleepWithContext(ctx, sleepTime); sleepErr != nil {
					return sleepErr
				}
				continue
			}
			return err
		} else if strings.Contains(err.Error(), "400") {
			// return remaining 400 BAD REQUEST immediately to parent without retry.
			return err
		} else {
			// Handle unknown error here.
			// We simply retry for 2 more times with 5 sec interval.
			log.Warnln("commitSticker: retrying... cause:", sanitizeErrorText(err))
			if i < telegramStickerAPIAttempts-1 {
				if sleepErr := sleepWithContext(ctx, 5*time.Second); sleepErr != nil {
					return sleepErr
				}
			}
		}
	}

	log.Warn("commitSticker: too many retries")
	return err
}

func editStickerEmoji(newEmojis []string, fid string, ud *UserData) error {
	return b.SetStickerEmojiList(ud.lastContext.Recipient(), fid, newEmojis)
}

// Receive and process user uploaded media file and convert to Telegram compliant format.
// Accept telebot Media and Sticker only.
func appendMedia(c tele.Context, notices ...*mediaProcessingNotice) error {
	log.Debugf("appendMedia: Received file, MType:%s, FileID:%s", c.Message().Media().MediaType(), c.Message().Media().MediaFile().FileID)
	var notice *mediaProcessingNotice
	if len(notices) > 0 {
		notice = notices[0]
	}
	setPhase := func(phase string) {
		if notice != nil {
			notice.setPhase(phase)
		}
	}
	var files []string
	var sfs []*StickerFile
	var err error
	var workDir string
	var savePath string

	ud := udFromCtx(c)
	ud.wg.Add(1)
	defer ud.wg.Done()
	ctx := ud.ctx

	if ud.stickerData.cAmount+len(ud.stickerData.stickers) > 120 {
		return errors.New("sticker set already full 此贴图包已满")
	}

	//Incoming media is a sticker.
	if c.Message().Sticker != nil && ((c.Message().Sticker.Type == tele.StickerCustomEmoji) == ud.stickerData.isCustomEmoji) {
		setPhase("正在登记贴图")
		var format string
		if c.Message().Sticker.Video {
			format = "video"
		} else {
			format = "static"
		}
		sfs = append(sfs, &StickerFile{
			fileID: c.Message().Sticker.FileID,
			format: format,
		})
		log.Debugf("One received sticker file OK. ID:%s", c.Message().Sticker.FileID)
		goto CONTINUE
	}

	workDir = ud.workDir
	savePath = uploadedMediaSavePath(c.Message(), workDir, secHex(4))

	setPhase("正在从 Telegram 下载文件")
	err = downloadTelegramFile(c.Bot(), c.Message().Media().MediaFile(), savePath)
	if err != nil {
		return fmt.Errorf("download media: %w", err)
	}

	if guessIsArchive(savePath) {
		setPhase("下载完成，正在解压压缩包")
		files = append(files, stickerSourceFiles(msbimport.ArchiveExtract(savePath))...)
	} else {
		setPhase("下载完成，正在转换文件")
		files = append(files, savePath)
	}
	if len(files) == 0 {
		return errors.New("archive did not contain any supported image or video files")
	}

	log.Debugln("appendMedia: Media downloaded to savepath:", savePath)
	setPhase(fmt.Sprintf("已找到 %d 个可处理文件，正在处理", len(files)))
	for fileIndex, f := range files {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		setPhase(fmt.Sprintf("正在处理文件（%d/%d）", fileIndex+1, len(files)))
		var cf string
		var err error
		//If incoming media is already a sticker, use the file as is.
		if c.Message().Sticker != nil && ((c.Message().Sticker.Type == "custom_emoji") == ud.stickerData.isCustomEmoji) {
			cf = f
		} else {
			cf, err = msbimport.ConverMediaToTGStickerSmart(f, ud.stickerData.isCustomEmoji)
		}

		if err != nil {
			if ctx != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return ctxErr
				}
			}
			if _, statErr := os.Stat(f); os.IsNotExist(statErr) {
				log.Warnln("appendMedia: source sticker disappeared during conversion:", f)
				return errors.New("source sticker disappeared during conversion")
			}
			log.Warnln("Failed processing one user sticker", err)
			c.Send("Failed processing one sticker file / 处理一张贴图文件失败：\n" + sanitizeErrorText(err))
			continue
		}
		sfs = append(sfs, &StickerFile{
			oPath: f,
			cPath: cf,
		})
		log.Debugf("One received file OK. oPath:%s | cPath:%s", f, cf)
	}

CONTINUE:
	if len(sfs) == 0 {
		return errors.New("download or convert error")
	}

	ud.stickerData.stickers = append(ud.stickerData.stickers, sfs...)
	setPhase("转换完成，正在整理文件")
	ud.stickerData.lAmount = len(ud.stickerData.stickers)
	replySFileOK(c, len(ud.stickerData.stickers))
	return nil
}

func guessIsArchive(f string) bool {
	f = strings.ToLower(f)
	archiveExts := []string{".rar", ".7z", ".zip", ".tar", ".gz", ".bz2", ".zst", ".rar5"}
	for _, ext := range archiveExts {
		if strings.HasSuffix(f, ext) {
			return true
		}
	}
	return false
}

func isArchiveUpload(message *tele.Message) bool {
	if message == nil || message.Document == nil {
		return false
	}
	if guessIsArchive(message.Document.FileName) {
		return true
	}
	// Some clients omit the filename; use the MIME type as a fallback.
	mimeType := strings.ToLower(message.Document.MIME)
	for _, marker := range []string{"zip", "rar", "7z", "tar", "gzip", "bzip", "zstd"} {
		if strings.Contains(mimeType, marker) {
			return true
		}
	}
	return false
}

// stickerSourceFiles skips archive metadata such as .DS_Store and AppleDouble
// files. Those files are commonly included by macOS-created ZIPs but are not
// images, and passing them to ImageMagick makes an otherwise valid archive look
// like a conversion failure. Use the source filename extension here rather than
// byte sniffing: valid image files in ZIPs may be reported as generic binary
// data before ImageMagick decodes them.
func stickerSourceFiles(files []string) []string {
	sources := make([]string, 0, len(files))
	for _, file := range files {
		name := filepath.Base(file)
		if name == ".DS_Store" || strings.HasPrefix(name, "._") || strings.Contains(file, "__MACOSX") {
			log.Debugf("Skipping archive metadata file: %s", file)
			continue
		}

		if !isStickerSourceFile(name) {
			log.Debugf("Skipping unsupported archive file: %s", file)
			continue
		}
		sources = append(sources, file)
	}
	return sources
}

func isStickerSourceFile(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".apng", ".avif", ".bmp", ".gif", ".heic", ".heif", ".jpeg", ".jpg", ".png", ".tif", ".tiff", ".webp", ".webm", ".mp4", ".mov":
		return true
	default:
		return false
	}
}

// uploadedMediaSavePath preserves the source extension whenever Telegram
// provides one. Photos do not carry a filename, so give them a JPEG extension;
// image documents without a filename use their MIME type as a fallback. This
// keeps image decoders that rely on extensions compatible with PNG and other
// images sent as files.
func uploadedMediaSavePath(message *tele.Message, workDir, baseName string) string {
	path := filepath.Join(workDir, baseName)
	if message == nil {
		return path
	}

	switch {
	case message.Document != nil:
		if ext := filepath.Ext(message.Document.FileName); ext != "" {
			return path + ext
		}
		if extensions, err := mime.ExtensionsByType(message.Document.MIME); err == nil && len(extensions) > 0 {
			return path + extensions[0]
		}
	case message.Animation != nil:
		if ext := filepath.Ext(message.Animation.FileName); ext != "" {
			return path + ext
		}
	case message.Photo != nil:
		return path + ".jpg"
	}

	return path
}

func verifyFloodedStickerSet(c tele.Context, fc int, ec int, desiredAmount int, ssn string) {
	time.Sleep(31 * time.Second)
	ss, err := b.StickerSet(ssn)
	if err != nil {
		return
	}
	if desiredAmount < len(ss.Stickers) {
		log.Warnf("A flooded sticker set duplicated! floodCount:%d, errorCount:%d, ssn:%s, desired:%d, got:%d", fc, ec, ssn, desiredAmount, len(ss.Stickers))
		log.Warnf("Attempting dedup!")
		workdir := filepath.Join(dataDir, secHex(8))
		os.MkdirAll(workdir, 0755)
		for si, s := range ss.Stickers {
			if si > 0 {
				fp := filepath.Join(workdir, strconv.Itoa(si-1)+".webp")
				f := filepath.Join(workdir, strconv.Itoa(si)+".webp")
				downloadTelegramFile(c.Bot(), &s.File, f)

				if compCRC32(f, fp) {
					b.DeleteSticker(s.FileID)
				}
			}
		}
		os.RemoveAll(workdir)
	} else if desiredAmount > len(ss.Stickers) {
		log.Warnf("A flooded sticker set missing sticker! floodCount:%d, errorCount:%d, ssn:%s, desired:%d, got:%d", fc, ec, ssn, desiredAmount, len(ss.Stickers))
		c.Reply("Sorry, this sticker set seems corrupted, please check.\n抱歉, 这个贴图包似乎有缺失贴图, 请检查一下.")
	} else {
		log.Infof("A flooded sticker set seems ok. floodCount:%d, errorCount:%d, ssn:%s, desired:%d, got:%d", fc, ec, ssn, desiredAmount, len(ss.Stickers))
	}
}
