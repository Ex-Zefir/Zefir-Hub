package bot

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestBannerFallback(t *testing.T) {
	t.Run("explicit refusal preserves the menu", func(t *testing.T) {
		f := setup(t)
		plain := f.b.http.Transport
		var methods []string
		var rich output
		f.b.http.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
			method := path.Base(r.URL.Path)
			methods = append(methods, method)
			if method != "sendRichMessage" {
				return plain.RoundTrip(r)
			}
			if err := json.NewDecoder(r.Body).Decode(&rich); err != nil {
				t.Fatal(err)
			}
			return &http.Response{StatusCode: http.StatusBadRequest,
				Body: io.NopCloser(strings.NewReader(`{"ok":false,"error_code":400}`))}, nil
		})
		f.command(101, 101, "/start")
		if !slices.Equal(methods, []string{"sendRichMessage", "sendMessage"}) || len(f.writes) != 1 {
			t.Fatalf("unexpected delivery attempts: %v", methods)
		}
		got := f.last()
		if len(rich.Rich.Blocks) != 2 || len(got.Rich.Blocks) != 0 || got.Text != rich.Rich.Blocks[1].Text ||
			got.Chat != rich.Chat || !got.Protected || !reflect.DeepEqual(got.Markup, rich.Markup) {
			t.Fatal("fallback changed the menu, content protection or destination")
		}
		f.choose(101, "Серверы")
		if f.last().Message != got.Message || !strings.Contains(f.last().Text, "Серверы") {
			t.Fatal("callback was not bound to the fallback message")
		}
	})

	t.Run("uncertain delivery is never retried", func(t *testing.T) {
		f := setup(t)
		var methods []string
		f.b.http.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
			methods = append(methods, path.Base(r.URL.Path))
			return nil, errors.New("connection lost after sending the request")
		})
		f.command(102, -1001, "/reboot")
		if !slices.Equal(methods, []string{"sendRichMessage"}) || len(f.b.actions) != 0 {
			t.Fatalf("network failure retried or left active buttons: %v", methods)
		}
	})
}
