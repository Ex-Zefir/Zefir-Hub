package rebootcard

import (
	"bytes"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
)

func TestCards(t *testing.T) {
	logo, _ := os.ReadFile("../web/logo.webp")
	mascot, _ := os.ReadFile("../web/mascot.jpg")
	rows := []Row{{"🇩🇪 Германия", "ok", ""}, {"🇪🇪 Эстония", "ok", ""}, {"🇳🇱 Нидерланды", "running", ""}, {"🇷🇺 Россия (Вход)", "queued", ""}, {"🇸🇪 Швеция", "queued", ""}}
	card := Card{Group: "VPN", Rows: rows, Elapsed: 84}
	for _, name := range []string{"running", "failure", "cooldown", "success", "single", "large"} {
		switch name {
		case "failure":
			card.Done = true
			rows[2].State = "failed"
			rows[3].State = "skipped"
			rows[4].State = "skipped"
		case "cooldown":
			rows[2].State = "cooldown"
			rows[3].State = "ok"
			rows[4].State = "ok"
		case "success":
			for i := range rows {
				rows[i].State = "ok"
			}
		case "single":
			card = Card{Rows: []Row{{"🇪🇪 Эстония", "running", "Жду агента"}}, Elapsed: 13}
		case "large":
			card = Card{Group: "Все серверы", Rows: append(append(rows, rows...), append(rows, rows...)...)}
		}
		data, err := Render(card, logo, mascot)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
		if err != nil || cfg.Width != width || cfg.Height < 600 {
			t.Fatal(cfg, err)
		}
		if dir := os.Getenv("ZEFIR_CARD_PREVIEW"); dir != "" {
			if err := os.WriteFile(filepath.Join(dir, name+".jpg"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
}
