package hub

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"zefir/internal/bot"
)

var spinner = []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")

func rebootTime(seconds int64) string {
	seconds = max(0, seconds)
	if seconds < 60 {
		return fmt.Sprintf("%d с", seconds)
	}
	return fmt.Sprintf("%d мин %02d с", seconds/60, seconds%60)
}
func rebootFrame(t int64) string { return string(spinner[(t/4)%int64(len(spinner))]) }

func singleRebootText(n *machine, t int64, finished string) string {
	j := n.Job
	elapsed := rebootTime(t - j.Accepted)
	if finished == bootOK {
		return fmt.Sprintf("✅ %s\nВ сети · %s", n.Name, elapsed)
	}
	if finished != "" {
		return "⚠️ " + n.Name + "\n" + finished
	}
	status := "Жду агента"
	switch j.Phase {
	case "sent":
		status = "Команда отправлена"
	case "accepted":
		status = "Перезагрузка"
	case "boot":
		status = "Проверяю службы"
	}
	return fmt.Sprintf("%s\n%s %s · %s", n.Name, rebootFrame(t), status, elapsed)
}

func (b *batch) rebootText(t int64) string {
	var rows []string
	ok, failed, skip, running := 0, 0, 0, 0
	for _, s := range b.Steps {
		icon := "▫️"
		switch s.State {
		case "ok":
			icon = "✅"
			ok++
		case "failed":
			icon = "❌"
			failed++
		case "skipped":
			icon = "⏸️"
			skip++
		case "running":
			icon = rebootFrame(t)
			running++
		}
		name := s.Name
		if s.Panel {
			name += " (панель)"
		}
		rows = append(rows, icon+" "+name)
	}
	total := len(rows)
	title := fmt.Sprintf("%s · %d/%d", b.Name, ok+failed+running, total)
	footer := fmt.Sprintf("В сети после перезапуска · %d/%d", ok, total)
	if b.Done {
		started := b.Started
		if started == 0 {
			started = b.Created
		}
		elapsed := rebootTime(t - started)
		if ok == total {
			title = fmt.Sprintf("%s · %d/%d", b.Name, total, total)
			footer = "Все в сети · " + elapsed
		} else {
			title = "⚠️ " + b.Name
			footer = fmt.Sprintf("В сети %d · ошибок %d · пропущено %d\n⏱ %s", ok, failed, skip, elapsed)
		}
	}
	return title + "\n\n" + strings.Join(rows, "\n") + "\n\n" + footer
}

// Frames are ephemeral. Generate them from persisted jobs, including after
// a panel restart. Never replace a group's list with a single member's update.
func (h *Hub) rebootFrames(t int64) []updateMsg {
	h.mu.Lock()
	defer h.mu.Unlock()
	var frames []updateMsg
	b := h.d.Batch
	if h.activeBatch() && b.Op == "reboot" && b.Chat != 0 && b.Message != 0 && h.role(b.User) && (b.Chat > 0 || b.Chat == h.d.Settings.Group) {
		frames = append(frames, updateMsg{b.Chat, b.Message, b.rebootText(t), true})
	}
	for _, n := range h.d.Machines {
		j := n.Job
		if j == nil || j.Chat == 0 || j.Message == 0 || !h.canRun(j) {
			continue
		}
		if h.activeBatch() && j.Chat == b.Chat && j.Message == b.Message {
			continue
		}
		frames = append(frames, updateMsg{j.Chat, j.Message, singleRebootText(n, t, ""), true})
	}
	return frames
}

func (h *Hub) deliverEdits(ctx context.Context) {
	ticker := time.NewTicker(4 * time.Second)
	defer ticker.Stop()
	last := map[int64]time.Time{}
	// Only one animation per chat per tick. Rotate through concurrent jobs.
	cursor := map[int64]int{}
	for {
		select {
		case <-ctx.Done():
			return
		case m := <-h.edits:
			err := h.tg.Edit(ctx, m.chat, m.id, m.text)
			if d := bot.RetryAfter(err); d > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(d):
				}
				err = h.tg.Edit(ctx, m.chat, m.id, m.text)
			}
			if err != nil && !m.transient {
				_, _ = h.tg.Send(ctx, m.chat, m.text)
			}
			last[m.chat] = time.Now()
		case <-ticker.C:
			if len(h.edits) > 0 {
				continue
			}
			byChat := map[int64][]updateMsg{}
			for _, m := range h.rebootFrames(now()) {
				byChat[m.chat] = append(byChat[m.chat], m)
			}
			for chat, list := range byChat {
				if len(h.edits) > 0 {
					break
				}
				if time.Since(last[chat]) < 3*time.Second {
					continue
				}
				slices.SortFunc(list, func(a, b updateMsg) int { return cmp.Compare(a.id, b.id) })
				m := list[cursor[chat]%len(list)]
				cursor[chat]++
				err := h.tg.Edit(ctx, m.chat, m.id, m.text)
				last[chat] = time.Now().Add(bot.RetryAfter(err))
			}
			for id, at := range last {
				if time.Since(at) > time.Minute {
					delete(last, id)
					delete(cursor, id)
				}
			}
		}
	}
}
