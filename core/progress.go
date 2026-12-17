package core

import (
	"strings"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
	tele "gopkg.in/telebot.v3"
)

// Telegram rate-limits edits of the same message, so progress updates must be
// throttled. The throttle coalesces instead of dropping: the newest text is kept
// and sent once the window closes, so the counter can never sit on a stale value
// just because its update landed inside the window.
const progressEditInterval = 3 * time.Second

type progressEditor struct {
	// edit delivers one progress text to Telegram. Injectable so the throttling
	// logic is testable without a bot.
	edit func(text string) error

	// interval overrides progressEditInterval when positive (used by tests).
	interval time.Duration
	// async moves throttled set() edits off the caller's goroutine so Telegram
	// editMessageText latency does not block sticker commits.
	async bool

	mu         sync.Mutex
	lastText   string
	lastSent   time.Time
	pending    string
	hasPending bool
	flushing   bool
	closed     bool
	wakeCh     chan struct{}
	stopCh     chan struct{}

	// sendMu keeps concurrent flushes (async worker, heartbeat, terminal setNow)
	// from racing each other into out-of-order edits.
	sendMu sync.Mutex
	wg     sync.WaitGroup
}

func newProgressEditor(originalText string, teleMsg *tele.Message, c tele.Context) *progressEditor {
	return &progressEditor{
		edit: func(text string) error {
			return editProgressMsg(0, 0, text, originalText, teleMsg, c)
		},
		async: true,
	}
}

// mediaProcessingNotice keeps file uploads observable while the synchronous
// download/extract/convert path is running. Telegram can take several minutes
// to deliver a large archive, so a single reply after appendMedia returns is
// not enough feedback for the user.
type mediaProcessingNotice struct {
	c       tele.Context
	message *tele.Message
	started time.Time
	done    chan struct{}
	wg      sync.WaitGroup
	once    sync.Once

	phaseMu sync.RWMutex
	phase   string
	editMu  sync.Mutex
	last    string
}

const mediaProcessingNoticeInterval = 8 * time.Second

func startMediaProcessingNotice(c tele.Context) (*mediaProcessingNotice, error) {
	initial := "已收到文件，正在下载、解压并转换，请稍候...\n\n" +
		"文件较大时可能需要几分钟，机器人仍在工作，完成后会继续提示。"
	message, err := c.Bot().Send(c.Recipient(), initial, &tele.SendOptions{ReplyTo: c.Message()})
	if err != nil {
		return nil, err
	}
	n := &mediaProcessingNotice{
		c:       c,
		message: message,
		started: time.Now(),
		done:    make(chan struct{}),
		phase:   "正在准备文件",
		last:    initial,
	}
	n.wg.Add(1)
	go n.run()
	return n, nil
}

func (n *mediaProcessingNotice) run() {
	defer n.wg.Done()
	ticker := time.NewTicker(mediaProcessingNoticeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			n.update(n.progressText())
		case <-n.done:
			return
		}
	}
}

func (n *mediaProcessingNotice) setPhase(phase string) {
	if n == nil {
		return
	}
	n.phaseMu.Lock()
	n.phase = phase
	n.phaseMu.Unlock()
}

func (n *mediaProcessingNotice) progressText() string {
	if n == nil {
		return ""
	}
	n.phaseMu.RLock()
	phase := n.phase
	n.phaseMu.RUnlock()
	return "文件处理中...\n阶段：" + phase +
		"\n已用时：" + time.Since(n.started).Truncate(time.Second).String() +
		"\n请不要重复发送，完成后会继续提示。"
}

func (n *mediaProcessingNotice) update(text string) {
	if n == nil || n.message == nil || text == "" {
		return
	}
	n.editMu.Lock()
	defer n.editMu.Unlock()
	if text == n.last {
		return
	}
	if _, err := n.c.Bot().Edit(n.message, text); err != nil {
		if !strings.Contains(err.Error(), "message is not modified") {
			log.Warnln("mediaProcessingNotice: edit failed:", err)
		}
		return
	}
	n.last = text
}

func (n *mediaProcessingNotice) stop(finalText string) {
	if n == nil {
		return
	}
	n.once.Do(func() {
		close(n.done)
		n.wg.Wait()
		n.update(finalText)
	})
}

func (p *progressEditor) editInterval() time.Duration {
	if p.interval > 0 {
		return p.interval
	}
	return progressEditInterval
}

func (p *progressEditor) ensureChannelsLocked() {
	if p.wakeCh == nil {
		p.wakeCh = make(chan struct{}, 1)
	}
	if p.stopCh == nil {
		p.stopCh = make(chan struct{})
	}
}

func (p *progressEditor) signalWakeLocked() {
	if p.wakeCh == nil {
		return
	}
	select {
	case p.wakeCh <- struct{}{}:
	default:
	}
}

// set records the newest progress text and sends it if the throttle window is
// open; otherwise it stays pending until the next set or flush. In async mode,
// set never blocks on Telegram editMessageText latency.
func (p *progressEditor) set(text string) {
	if !p.async {
		p.record(text)
		p.send(false)
		return
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.ensureChannelsLocked()
	p.pending = text
	p.hasPending = true
	if !p.flushing {
		p.flushing = true
		p.wg.Add(1)
		go p.runAsyncFlush()
	}
	p.signalWakeLocked()
	p.mu.Unlock()
}

// setNow bypasses the throttle and completes synchronously. For terminal states
// (last sticker, success), where losing the update or delivering it out of
// order would leave a permanently wrong message on screen.
func (p *progressEditor) setNow(text string) {
	p.sendMu.Lock()
	defer p.sendMu.Unlock()

	p.mu.Lock()
	p.pending = text
	p.hasPending = true
	p.signalWakeLocked()
	p.mu.Unlock()

	p.sendLocked(true)
}

// close stops any pending async throttle wait and waits for an in-flight edit
// to finish so no background goroutine leaks after a session completes.
func (p *progressEditor) close() {
	p.mu.Lock()
	if !p.closed {
		p.closed = true
		if p.stopCh != nil {
			close(p.stopCh)
		}
	}
	p.mu.Unlock()
	p.wg.Wait()
}

func (p *progressEditor) runAsyncFlush() {
	defer p.wg.Done()
	for {
		p.mu.Lock()
		if p.closed || !p.hasPending {
			p.flushing = false
			p.mu.Unlock()
			return
		}
		if p.pending == p.lastText {
			p.hasPending = false
			p.flushing = false
			p.mu.Unlock()
			return
		}
		wait := p.editInterval() - time.Since(p.lastSent)
		wakeCh := p.wakeCh
		stopCh := p.stopCh
		p.mu.Unlock()

		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-stopCh:
				timer.Stop()
				p.mu.Lock()
				p.flushing = false
				p.mu.Unlock()
				return
			case <-wakeCh:
				timer.Stop()
				continue
			case <-timer.C:
			}
		}

		p.send(false)
	}
}

func (p *progressEditor) record(text string) {
	p.mu.Lock()
	p.pending = text
	p.hasPending = true
	p.mu.Unlock()
}

func (p *progressEditor) send(force bool) {
	p.sendMu.Lock()
	defer p.sendMu.Unlock()
	p.sendLocked(force)
}

func (p *progressEditor) sendLocked(force bool) {
	p.mu.Lock()
	if !p.hasPending {
		p.mu.Unlock()
		return
	}
	// Identical text is rejected by Telegram anyway; drop it instead of burning
	// a call from the rate budget.
	if p.pending == p.lastText {
		p.hasPending = false
		p.mu.Unlock()
		return
	}
	if !force && time.Since(p.lastSent) < p.editInterval() {
		p.mu.Unlock()
		return
	}
	text := p.pending
	p.hasPending = false
	p.lastText = text
	p.lastSent = time.Now()
	p.mu.Unlock()

	err := p.edit(text)
	if err == nil {
		return
	}
	if strings.Contains(err.Error(), "message is not modified") {
		return
	}
	// The edit never landed, so Telegram still shows the previous text; forget it
	// so an identical follow-up isn't deduped away.
	log.Warnln("progressEditor: edit failed:", err)
	p.mu.Lock()
	if p.lastText == text {
		p.lastText = ""
	}
	p.mu.Unlock()
}
