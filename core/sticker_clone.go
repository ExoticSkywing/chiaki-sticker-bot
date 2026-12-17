package core

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"

	tele "gopkg.in/telebot.v3"
)

const (
	cloneStateSource = "waitCloneSource"
	cloneStateTitle  = "waitCloneTitle"
	cloneStateType   = "waitCloneType"
	cloneStateID     = "waitCloneID"
)

var (
	errCloneSourceMissing = errors.New("clone source is missing")
	errCloneReadFailed    = errors.New("unable to read that sticker set")
	errCloneMaskSet       = errors.New("mask sticker sets are not supported")
	errCloneEmptySet      = errors.New("sticker set is empty")
)

// cmdClone is an administrator-only shortcut for cloning an existing Telegram
// sticker set without downloading, transcoding, or re-uploading its files.
func cmdClone(c tele.Context) error {
	return startClone(c, c.Message(), true)
}

// startClone starts the clone conversation from either a /clone command or a
// source message referenced by an inline-button callback.
func startClone(c tele.Context, source *tele.Message, stripCommand bool) error {
	if !cloneAdminAuthorized(c.Sender(), msbconf.AdminUid) {
		return sendCloneAdminOnly(c)
	}

	ud := initUserData(c, "clone", cloneStateSource)
	setID, err := resolveCloneSourceSetID(c.Bot(), source, stripCommand)
	if errors.Is(err, errCloneSourceMissing) {
		return sendAskCloneSource(c)
	}
	if err != nil {
		endSession(c)
		return sendBadCloneSource(c)
	}
	if err := prepareCloneSource(c, ud, setID); err != nil {
		endSession(c)
		return sendClonePreparationError(c, err)
	}
	return sendAskCloneTitle(c, ud.stickerData.stickerSet)
}

func waitCloneSource(c tele.Context) error {
	if !cloneAdminAuthorized(c.Sender(), msbconf.AdminUid) {
		return sendCloneAdminOnly(c)
	}
	ud := udFromCtx(c)
	if ud == nil {
		return sendNoSessionWarning(c)
	}
	setID, err := resolveCloneSourceSetID(c.Bot(), c.Message(), false)
	if err != nil {
		return sendBadCloneSource(c)
	}
	if err := prepareCloneSource(c, ud, setID); err != nil {
		return sendClonePreparationError(c, err)
	}
	return sendAskCloneTitle(c, ud.stickerData.stickerSet)
}

func prepareCloneSource(c tele.Context, ud *UserData, setID string) error {
	ss, err := c.Bot().StickerSet(setID)
	if err != nil {
		return errCloneReadFailed
	}
	if ss.Type == tele.StickerMask {
		return errCloneMaskSet
	}
	if len(ss.Stickers) == 0 {
		return errCloneEmptySet
	}

	ud.lineData.Category = "Telegram clone"
	ud.lineData.Id = ss.Name
	ud.stickerData.stickerSet = ss
	ud.stickerData.stickerSetType = ss.Type
	ud.stickerData.isCustomEmoji = ss.Type == tele.StickerCustomEmoji
	ud.stickerData.stickers = cloneStickerFiles(ss)
	ud.stickerData.lAmount = len(ud.stickerData.stickers)
	setState(c, cloneStateTitle)
	return nil
}

func cloneStickerFiles(ss *tele.StickerSet) []*StickerFile {
	files := make([]*StickerFile, 0, len(ss.Stickers))
	for _, sticker := range ss.Stickers {
		emoji := sticker.Emoji
		if emoji == "" {
			emoji = "⭐"
		}
		files = append(files, &StickerFile{
			fileID: sticker.FileID,
			format: cloneStickerFormat(sticker),
			emojis: []string{emoji},
		})
	}
	return files
}

func cloneStickerFormat(sticker tele.Sticker) string {
	if sticker.Video {
		return "video"
	}
	if sticker.Animated {
		return "animated"
	}
	return "static"
}

func waitCloneTitle(c tele.Context) error {
	if !cloneAdminAuthorized(c.Sender(), msbconf.AdminUid) {
		return sendCloneAdminOnly(c)
	}
	ud := udFromCtx(c)
	if ud == nil || ud.stickerData == nil || ud.stickerData.stickerSet == nil {
		return sendNoSessionWarning(c)
	}

	if c.Callback() != nil {
		if c.Callback().Data != CB_CLONE_DEFAULT_TITLE {
			return c.Send("Please send a title or use the button. /quit\n请发送标题或点击按钮。")
		}
		ud.stickerData.title = ud.stickerData.stickerSet.Title
	} else {
		ud.stickerData.title = strings.TrimSpace(c.Message().Text)
	}
	if !checkTitle(ud.stickerData.title) {
		return c.Send("Invalid title. Please try again or /quit.\n标题无效，请重新发送。")
	}

	if ud.stickerData.stickerSet.Type == tele.StickerRegular {
		setState(c, cloneStateID)
		return sendAskID(c)
	}
	setState(c, cloneStateType)
	return sendAskCloneType(c, ud.stickerData.stickerSet.Type)
}

func waitCloneType(c tele.Context) error {
	if !cloneAdminAuthorized(c.Sender(), msbconf.AdminUid) {
		return sendCloneAdminOnly(c)
	}
	ud := udFromCtx(c)
	if ud == nil || ud.stickerData == nil || ud.stickerData.stickerSet == nil {
		return sendNoSessionWarning(c)
	}
	if c.Callback() == nil {
		return c.Send("Please choose the target type. /quit\n请选择目标贴图包类型。")
	}

	switch c.Callback().Data {
	case CB_CLONE_REGULAR:
		ud.stickerData.stickerSetType = tele.StickerRegular
		ud.stickerData.isCustomEmoji = false
	case CB_CLONE_SOURCE_TYPE:
		ud.stickerData.stickerSetType = ud.stickerData.stickerSet.Type
		ud.stickerData.isCustomEmoji = ud.stickerData.stickerSetType == tele.StickerCustomEmoji
	default:
		return c.Send("Please choose the target type. /quit\n请选择目标贴图包类型。")
	}

	setState(c, cloneStateID)
	return sendAskID(c)
}

func waitCloneID(c tele.Context) error {
	if !cloneAdminAuthorized(c.Sender(), msbconf.AdminUid) {
		return sendCloneAdminOnly(c)
	}
	ud := udFromCtx(c)
	if ud == nil || ud.stickerData == nil {
		return sendNoSessionWarning(c)
	}

	var id string
	if c.Callback() != nil && c.Callback().Data == "auto" {
		id = "sticker_" + secHex(4)
	} else {
		id = strings.TrimSpace(c.Message().Text)
		if regexAlphanum.FindString(id) != id || !checkID(id) {
			return sendBadIDWarn(c)
		}
	}
	id += "_by_" + botName
	if _, err := c.Bot().StickerSet(id); err == nil {
		return sendIDOccupiedWarn(c)
	}
	ud.stickerData.id = id
	setState(c, ST_PROCESSING)

	if !ud.beginSessionWork() {
		if err := sessionContextErr(ud); err != nil {
			return err
		}
		return nil
	}
	sessionWorkDone := false
	defer func() {
		if !sessionWorkDone {
			ud.endSessionWork()
		}
	}()
	err := submitStickerSetAuto(true, c)
	ud.endSessionWork()
	sessionWorkDone = true
	if err != nil {
		return err
	}
	endSession(c)
	return nil
}

func resolveCloneSourceSetID(bot *tele.Bot, message *tele.Message, stripCommand bool) (string, error) {
	if message != nil && message.Sticker != nil && message.Sticker.SetName != "" {
		return message.Sticker.SetName, nil
	}
	if message != nil && findLink(message.Text) == "" {
		if id := firstCustomEmojiID(message); id != "" {
			sticker, err := lookupCustomEmojiSticker(bot, id)
			if err != nil || sticker == nil || sticker.SetName == "" {
				return "", errCloneReadFailed
			}
			return sticker.SetName, nil
		}
	}
	return cloneSourceSetID(message, stripCommand)
}

func cloneSourceSetID(message *tele.Message, stripCommand bool) (string, error) {
	if message == nil {
		return "", errCloneSourceMissing
	}
	if message.Sticker != nil && message.Sticker.SetName != "" {
		return message.Sticker.SetName, nil
	}

	text := strings.TrimSpace(message.Text)
	if stripCommand {
		fields := strings.Fields(text)
		if len(fields) < 2 {
			return "", errCloneSourceMissing
		}
		text = strings.Join(fields[1:], " ")
	}
	if text == "" {
		return "", errCloneSourceMissing
	}

	setID := text
	if link := findLink(text); link != "" {
		u, err := url.Parse(link)
		if err != nil || !strings.EqualFold(u.Hostname(), "t.me") {
			return "", errors.New("not a Telegram sticker link")
		}
		setID = path.Base(strings.TrimSuffix(u.Path, "/"))
	}
	if setID == "." || setID == "/" || regexAlphanum.FindString(setID) != setID || len(setID) > 64 {
		return "", errors.New("invalid Telegram sticker set ID")
	}
	return setID, nil
}

func cloneAdminAuthorized(sender *tele.User, adminUID int64) bool {
	return sender != nil && adminUID != 0 && sender.ID == adminUID
}

func sendCloneAdminOnly(c tele.Context) error {
	return c.Send("Sorry, this command is available to the administrator only.\n抱歉，该功能仅限管理员使用。")
}

func sendAskCloneSource(c tele.Context) error {
	return c.Send("Send a sticker or custom emoji from the source set, its Telegram share link (addstickers/addemoji), or its set ID. /quit\n" +
		"请发送来源贴图包/表情包中的任意贴图或自定义表情、Telegram 分享链接（addstickers/addemoji）或贴图包 ID。")
}

func sendBadCloneSource(c tele.Context) error {
	return c.Send("Invalid source. Send a Telegram sticker, custom emoji, sticker/emoji-set share link, or set ID. /quit\n" +
		"来源无效，请发送 Telegram 贴图、自定义表情、分享链接或贴图包 ID。")
}

func sendClonePreparationError(c tele.Context, err error) error {
	switch {
	case errors.Is(err, errCloneMaskSet):
		return c.Send("Mask sticker sets cannot be cloned safely because Telegram does not expose all mask metadata here. /quit\n" +
			"暂不支持复制面具贴图包，因为 Telegram 在此处没有提供完整的面具位置元数据。")
	case errors.Is(err, errCloneEmptySet):
		return c.Send("This sticker set is empty. Please choose another one. /quit\n该贴图包为空，请更换贴图包。")
	default:
		return c.Send("Unable to read that sticker set. Please send another sticker or share link. /quit\n" +
			"无法读取该贴图包，请换一张贴图或分享链接。")
	}
}

func sendAskCloneTitle(c tele.Context, source *tele.StickerSet) error {
	selector := &tele.ReplyMarkup{}
	useOriginal := selector.Data("Use original title/沿用原标题", CB_CLONE_DEFAULT_TITLE)
	selector.Inline(selector.Row(useOriginal))
	return c.Send(fmt.Sprintf("Source loaded: %d stickers. No files will be downloaded or converted.\n"+
		"已读取来源贴图包，共 %d 张；不会下载或转换文件。\n\n"+
		"Send a title for the new set, or use the original title below:\n"+
		"请发送新贴图包标题，或点击下方按钮沿用原标题：\n<code>%s</code>",
		len(source.Stickers), len(source.Stickers), escapeTagMark(source.Title)), tele.ModeHTML, selector)
}

func sendAskCloneType(c tele.Context, sourceType string) error {
	selector := &tele.ReplyMarkup{}
	regular := selector.Data("Regular sticker set/普通贴纸包", CB_CLONE_REGULAR)
	sourceLabel := "Keep source type/沿用来源类型"
	if sourceType == tele.StickerCustomEmoji {
		sourceLabel = "Custom Emoji/沿用表情贴类型"
	}
	source := selector.Data(sourceLabel, CB_CLONE_SOURCE_TYPE)
	selector.Inline(selector.Row(regular), selector.Row(source))
	return c.Send("Choose the target sticker-set type.\n请选择目标贴图包类型：", selector)
}
