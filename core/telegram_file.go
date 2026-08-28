package core

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	tele "gopkg.in/telebot.v3"
)

// openTelegramFile supports both Telegram's cloud Bot API and a Local Bot API
// server. Local mode returns an absolute path instead of a /file URL, so the
// Local Bot API data volume must be mounted read-only at the same path here.
func openTelegramFile(bot *tele.Bot, file *tele.File) (io.ReadCloser, error) {
	if msbconf.BotAPIURL == "" {
		return bot.File(file)
	}

	localPath := file.FilePath
	if !filepath.IsAbs(localPath) {
		remote, err := bot.FileByID(file.FileID)
		if err != nil {
			return nil, err
		}
		localPath = remote.FilePath
		file.FilePath = localPath
	}
	if !filepath.IsAbs(localPath) {
		return nil, fmt.Errorf("Local Bot API returned a non-local file path: %q", localPath)
	}
	reader, err := os.Open(localPath)
	if err != nil {
		return nil, fmt.Errorf("open Local Bot API file %q: %w", localPath, err)
	}
	return reader, nil
}

func downloadTelegramFile(bot *tele.Bot, file *tele.File, destination string) error {
	reader, err := openTelegramFile(bot, file)
	if err != nil {
		return err
	}
	defer reader.Close()

	output, err := os.Create(destination)
	if err != nil {
		return err
	}
	if _, err := io.Copy(output, reader); err != nil {
		output.Close()
		return err
	}
	if err := output.Close(); err != nil {
		return err
	}
	file.FileLocal = destination
	return nil
}
