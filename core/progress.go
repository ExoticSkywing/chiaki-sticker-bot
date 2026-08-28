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

	mu         sync.Mutex
	lastText   string
	lastSent   time.Time
	pending    string
	hasPending bool

	// sendMu keeps concurrent flushes (heartbeat goroutine vs main flow) from
	// racing each other into out-of-order edits.
	sendMu sync.Mutex
}

func newProgressEditor(originalText string, teleMsg *tele.Message, c tele.Context) *progressEditor {
	return &progressEditor{
		edit: func(text string) error {
			return editProgressMsg(0, 0, text, originalText, teleMsg, c)
		},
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

// set records the newest progress text and sends it if the throttle window is
// open; otherwise it stays pending until the next set or flush.
func (p *progressEditor) set(text string) {
	p.record(text)
	p.send(false)
}

// setNow bypasses the throttle. For terminal states (last sticker, success),
// where losing the update would leave a permanently wrong message on screen.
func (p *progressEditor) setNow(text string) {
	p.record(text)
	p.send(true)
}

func (p *progressEditor) record(text string) {
	p.mu.Lock()
	p.pending = text
	p.hasPending = true
	p.mu.Unlock()
}

func (p *progressEditor) send(force bool) {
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
	if !force && time.Since(p.lastSent) < progressEditInterval {
		p.mu.Unlock()
		return
	}
	text := p.pending
	p.hasPending = false
	p.lastText = text
	p.lastSent = time.Now()
	p.mu.Unlock()

	p.sendMu.Lock()
	err := p.edit(text)
	p.sendMu.Unlock()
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
