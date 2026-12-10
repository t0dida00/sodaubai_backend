package crawler

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// PageState says whether the account could read the page.
type PageState int

const (
	// PageOK: logged in, the page loaded.
	PageOK PageState = iota
	// PageLoggedOut: the platform asked to log in; the stored session is gone.
	PageLoggedOut
	// PageCheckpoint: the platform asked the account to verify itself.
	PageCheckpoint
)

// Page is what was read from one group.
type Page struct {
	State PageState
	// Payloads are the JSON documents the page loaded (see Extract).
	Payloads []string
	// Logo is the channel's avatar at the platform, "" when none was found.
	Logo string
}

// Fetcher reads a group's feed with the session kept in profileDir.
type Fetcher interface {
	Fetch(ctx context.Context, profileDir, url string) (Page, error)
}

// Browser is a Fetcher that can also let a person log an account in.
type Browser interface {
	Fetcher
	// Login opens a window for a person to log in; see Chrome.Login.
	Login(ctx context.Context, profileDir string, wait time.Duration) error
}

// Chrome drives a real Chrome with one profile directory per account. The
// profile holds the session a person created by logging in themselves (Login):
// no password or cookie goes through this program or the database. It is a
// plain browser: no proxy, no fingerprint changes, no captcha solving; when the
// platform stops the account, the crawler stops too.
type Chrome struct {
	// Headed shows the browser window while crawling.
	Headed bool
	// Scrolls is how many times the feed is scrolled to load older posts.
	Scrolls int
	// Path is the Chrome binary; empty to find the installed one.
	Path string
	// NoSandbox starts Chrome without its own sandbox. Only for a container,
	// which is the isolation there and does not let Chrome build its sandbox.
	NoSandbox bool
}

// The pause between two scrolls: long enough for the feed to load, and no
// faster than a person reads.
const scrollPause = 3 * time.Second

func (c Chrome) start(ctx context.Context, profileDir string, headed bool) (context.Context, context.CancelFunc, error) {
	if err := os.MkdirAll(profileDir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("create profile directory: %w", err)
	}
	clearSingletonLocks(profileDir)
	opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	opts = append(opts, chromedp.UserDataDir(profileDir), chromedp.WindowSize(1280, 900))
	if headed {
		opts = append(opts, chromedp.VisibleWindow)
	}
	if c.Path != "" {
		opts = append(opts, chromedp.ExecPath(c.Path))
	}
	if c.NoSandbox {
		opts = append(opts, chromedp.NoSandbox)
	}
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(ctx, opts...)
	tabCtx, cancelTab := chromedp.NewContext(allocCtx)
	cancel := func() {
		// Close Chrome properly so it writes the session to the profile.
		closeCtx, done := context.WithTimeout(context.WithoutCancel(tabCtx), 10*time.Second)
		_ = chromedp.Cancel(closeCtx)
		done()
		cancelTab()
		cancelAlloc()
	}
	return tabCtx, cancel, nil
}

// singletonLocks are the files Chrome writes to claim a profile. They name the
// process holding it; Chrome removes them when it exits normally.
var singletonLocks = []string{"SingletonLock", "SingletonCookie", "SingletonSocket"}

// clearSingletonLocks removes the claim a previous Chrome left on the profile.
//
// A crawl that runs out of time is cancelled, which kills Chrome before it can
// clean up. The next crawl with the same account then finds the lock, believes
// another Chrome is using the profile and waits for it — until that crawl times
// out too and leaves the lock behind again. One killed browser would otherwise
// stop that account for good, while the other accounts keep working.
//
// Only one crawl uses a profile at a time (the pass holds the browser lock per
// bot), so a lock found here is always stale.
func clearSingletonLocks(profileDir string) {
	for _, name := range singletonLocks {
		_ = os.Remove(filepath.Join(profileDir, name))
	}
}

// Fetch opens the group, scrolls its feed and returns the JSON it loaded.
func (c Chrome) Fetch(ctx context.Context, profileDir, url string) (Page, error) {
	tab, cancel, err := c.start(ctx, profileDir, c.Headed)
	if err != nil {
		return Page{}, err
	}
	defer cancel()

	// The feed's responses, noted as they finish loading and read between two scrolls.
	var (
		mu       sync.Mutex
		feed     = map[network.RequestID]bool{}
		finished []network.RequestID
	)
	if _, err := chromedp.Call(tab, network.Enable, network.EnableParams{}); err != nil {
		return Page{}, fmt.Errorf("start browser: %w", err)
	}
	if err := chromedp.Listen(tab, func(ev any) {
		switch e := ev.(type) {
		case *network.EventResponseReceived:
			if e.Response != nil && strings.Contains(e.Response.URL, "/api/graphql") {
				mu.Lock()
				feed[e.RequestID] = true
				mu.Unlock()
			}
		case *network.EventLoadingFinished:
			mu.Lock()
			if feed[e.RequestID] {
				finished = append(finished, e.RequestID)
			}
			mu.Unlock()
		}
	}); err != nil {
		return Page{}, fmt.Errorf("listen to the page: %w", err)
	}
	var payloads []string
	collect := func() {
		mu.Lock()
		ids := finished
		finished = nil
		mu.Unlock()
		for _, id := range ids {
			res, err := chromedp.Call(tab, network.GetResponseBody, network.GetResponseBodyParams{RequestID: id})
			if err == nil {
				payloads = append(payloads, string(res.Body))
			}
		}
	}

	if err := chromedp.Do(tab, chromedp.Navigate(url), chromedp.Sleep(scrollPause)); err != nil {
		return Page{}, fmt.Errorf("open %s: %w", url, err)
	}
	location, err := chromedp.Run(tab, chromedp.Location())
	if err != nil {
		return Page{}, fmt.Errorf("open %s: %w", url, err)
	}
	loginForm, err := chromedp.Run(tab, chromedp.Evaluate[bool](`!!document.querySelector('form#login_form, input[name="pass"]')`))
	if err != nil {
		return Page{}, fmt.Errorf("open %s: %w", url, err)
	}
	switch {
	case strings.Contains(location, "/checkpoint"):
		return Page{State: PageCheckpoint}, nil
	case loginForm || strings.Contains(location, "/login"):
		return Page{State: PageLoggedOut}, nil
	}

	// The posts already on the page are embedded in it; the older ones arrive while scrolling.
	embedded, err := chromedp.Run(tab, chromedp.Evaluate[[]string](
		`Array.from(document.querySelectorAll('script[type="application/json"]')).map(s => s.textContent)`,
	))
	if err != nil {
		return Page{}, fmt.Errorf("read page data: %w", err)
	}
	collect()
	for range c.Scrolls {
		wait := scrollPause + time.Duration(rand.Int64N(int64(2*time.Second)))
		if err := chromedp.Do(tab,
			chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, document.body.scrollHeight)`),
			chromedp.Sleep(wait),
		); err != nil {
			return Page{}, fmt.Errorf("scroll: %w", err)
		}
		collect()
	}
	// The avatar of the group, page or profile; a missing one is not a failure
	logo, err := chromedp.Run(tab, chromedp.Evaluate[string](avatarScript))
	if err != nil {
		logo = ""
	}
	return Page{State: PageOK, Payloads: append(embedded, payloads...), Logo: logo}, nil
}

// avatarScript reads the channel's avatar from the page: the first square
// image of the platform's media servers in the header, which is the group's,
// page's or person's own picture. "" when the page shows none.
const avatarScript = `(() => {
  const header = document.querySelector('[role="main"]') || document.body;
  for (const img of header.querySelectorAll("image, img")) {
    const src = img.getAttribute("xlink:href") || img.currentSrc || img.src || "";
    if (!/^https:\/\/[^/]*fbcdn\.net\//.test(src)) continue;
    const box = img.getBoundingClientRect();
    if (box.width < 32 || box.height < 32) continue;
    if (Math.abs(box.width - box.height) > 4) continue;
    return src;
  }
  return "";
})()`

// ErrLoginNotFinished: the login window was closed, or the wait ended, before the account was logged in.
var ErrLoginNotFinished = errors.New("login not finished")

// Login opens a browser window on the platform so a person can log the account
// in themselves; the session stays in profileDir. It returns once the account
// is logged in (the window then closes by itself), or with ErrLoginNotFinished
// if the window is closed or wait runs out first.
func (c Chrome) Login(ctx context.Context, profileDir string, wait time.Duration) error {
	ctx, stop := context.WithTimeout(ctx, wait)
	defer stop()
	tab, cancel, err := c.start(ctx, profileDir, true)
	if err != nil {
		return err
	}
	defer cancel()

	if err := chromedp.Do(tab, chromedp.Navigate("https://www.facebook.com/")); err != nil {
		return fmt.Errorf("open facebook: %w", err)
	}
	for {
		select {
		case <-tab.Done():
			return ErrLoginNotFinished
		case <-time.After(2 * time.Second):
		}
		location, err := chromedp.Run(tab, chromedp.Location())
		if err != nil {
			return ErrLoginNotFinished // the window was closed
		}
		// Only whether the session cookie exists is read, never its value.
		res, err := chromedp.Call(tab, network.GetCookies, network.GetCookiesParams{URLs: []string{"https://www.facebook.com/"}})
		if err != nil {
			return ErrLoginNotFinished
		}
		loggedIn := false
		for _, ck := range res.Cookies {
			loggedIn = loggedIn || ck.Name == "c_user"
		}
		inFlow := strings.Contains(location, "/checkpoint") || strings.Contains(location, "/login") || strings.Contains(location, "two_step")
		if loggedIn && !inFlow {
			// Let the page settle so the session is complete before the window closes.
			select {
			case <-tab.Done():
			case <-time.After(5 * time.Second):
			}
			return nil
		}
	}
}
