package app

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"
)

// CopyText uses the native clipboard, including on webviews without the
// browser Clipboard API.
func (s *Service) CopyText(text string) error {
	return mygo.Clipboard.Write(transfer.TextData(text))
}

// OpenHomepage opens station links in the default browser.
func (s *Service) OpenHomepage(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("radio:invalidURL")
	}
	return mygo.Shell.OpenExternal(u.String())
}

// SetFullScreen toggles native full screen on the calling window (used by Zen Mode).
func (s *Service) SetFullScreen(ctx context.Context, on bool) error {
	win := mygo.CallerWindow(ctx)
	if win == nil {
		return nil
	}
	mygo.RunOnMain(func() {
		if !win.IsDestroyed() {
			win.SetFullScreen(on)
		}
	})
	return nil
}

// IsFullScreen reports whether the calling window is currently in native full screen.
func (s *Service) IsFullScreen(ctx context.Context) bool {
	win := mygo.CallerWindow(ctx)
	if win == nil || win.IsDestroyed() {
		return false
	}
	return win.IsFullScreen()
}
