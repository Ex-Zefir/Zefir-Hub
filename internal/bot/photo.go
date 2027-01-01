package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"
	"unicode/utf16"
)

func mediaRefused(err error) bool {
	var refusal *apiError
	return errors.As(err, &refusal) && (refusal.code == http.StatusBadRequest ||
		refusal.code == http.StatusForbidden || refusal.code == http.StatusNotFound)
}

func fitsCaption(text string) bool {
	return len(utf16.Encode([]rune(text))) <= 1024
}

// Upload the embedded JPEG directly. The menu must also work if Telegram
// cannot reach the panel's web server or the client lacks rich messages.
func (b *Bot) sendRebootPhoto(ctx context.Context, chat, thread int64, text string, keys keyboard) (int64, error) {
	if len(b.rebootPhoto) == 0 || !fitsCaption(text) {
		return 0, errors.New("не удалось подготовить баннер перезагрузки")
	}
	fields := map[string]string{"chat_id": strconv.FormatInt(chat, 10)}
	if text != "" {
		fields["caption"] = text
	}
	if chat > 0 {
		fields["protect_content"] = "true"
	}
	if thread > 0 {
		fields["message_thread_id"] = strconv.FormatInt(thread, 10)
	}
	if len(keys) > 0 {
		markup, err := json.Marshal(payload{"inline_keyboard": keys})
		if err != nil {
			return 0, err
		}
		fields["reply_markup"] = string(markup)
	}
	return b.uploadPhoto(ctx, "sendPhoto", fields, b.rebootPhoto)
}

// EditRebootCard replaces the image in place; no public asset URL or
// second chat message is needed. A rejected upload falls back to text.
func (b *Bot) EditRebootCard(ctx context.Context, chat, id int64, jpg []byte, text string) error {
	if id <= 0 || len(jpg) == 0 {
		return b.Edit(ctx, chat, id, text)
	}
	fields := map[string]string{
		"chat_id": strconv.FormatInt(chat, 10), "message_id": strconv.FormatInt(id, 10),
		"media":        `{"type":"photo","media":"attach://photo"}`,
		"reply_markup": `{"inline_keyboard":[]}`,
	}
	_, err := b.uploadPhoto(ctx, "editMessageMedia", fields, jpg)
	if errors.Is(err, errUnchanged) {
		return nil
	}
	if mediaRefused(err) {
		return b.Edit(ctx, chat, id, text)
	}
	return err
}
func (b *Bot) uploadPhoto(ctx context.Context, method string, fields map[string]string, jpg []byte) (int64, error) {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for k, value := range fields {
		if err := w.WriteField(k, value); err != nil {
			return 0, err
		}
	}
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", `form-data; name="photo"; filename="tg-reboot.jpg"`)
	header.Set("Content-Type", "image/jpeg")
	part, err := w.CreatePart(header)
	if err != nil {
		return 0, err
	}
	if _, err := part.Write(jpg); err != nil {
		return 0, err
	}
	if err := w.Close(); err != nil {
		return 0, err
	}
	var sent message
	err = b.request(ctx, method, w.FormDataContentType(), body.Bytes(), &sent)
	return sent.ID, err
}

func (b *Bot) caption(ctx context.Context, chat, id int64, text string, keys keyboard) (int64, error) {
	if !fitsCaption(text) {
		return 0, errors.New("текст не помещается в подпись фотографии")
	}
	if keys == nil {
		keys = keyboard{}
	}
	var sent message
	p := payload{
		"chat_id": chat, "message_id": id, "caption": text,
		"reply_markup": payload{"inline_keyboard": keys},
	}
	if title, _, ok := strings.Cut(text, "\n"); ok && title != "" {
		p["caption_entities"] = []payload{{"type": "bold", "offset": 0, "length": len(utf16.Encode([]rune(title)))}}
	}
	err := b.call(ctx, "editMessageCaption", p, &sent)
	return sent.ID, err
}

func (s *screen) showReboot(text string, keys keyboard) bool {
	if s.msg == 0 {
		id, err := s.bot.sendRebootPhoto(s.ctx, s.chat, s.thread, text, keys)
		if !mediaRefused(err) {
			s.photo = err == nil
			return s.bindMessage(id, err)
		}
		// Avoid retries after ambiguous network failures. Never log the token,
		// the chat ID or Telegram's raw response.
		log.Printf("telegram sendPhoto /reboot: %v, показываем текстовое меню", err)
	}
	// Text-only menus need a title. Photo edits keep the empty caption
	// to clear the previous screen's prompt when navigating back.
	if !s.photo && text == "" {
		text = "Перезагрузка VPS"
	}
	return s.show(text, keys)
}
