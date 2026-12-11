package mediastore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/db/sqlc"
)

const (
	// Every is how often new media is looked for.
	Every = 30 * time.Second
	// SweepEvery is how often files no post points at any more are deleted.
	SweepEvery = time.Hour
	// BatchSize is the most files downloaded in one pass.
	BatchSize = 20
	// MaxAttempts is how many times a download is tried before it is given up.
	MaxAttempts = 3
	// MaxImageBytes and MaxVideoBytes are the largest files kept.
	MaxImageBytes = 25 << 20
	MaxVideoBytes = 300 << 20
)

// SourceHosts are the hosts media is downloaded from: the platforms' own media
// servers. An address read from a post is never fetched from anywhere else.
// Threads serves its media from Instagram's servers, since it runs on the same
// stack, so a Threads post's photos and videos come from cdninstagram.com.
var SourceHosts = []string{"fbcdn.net", "cdninstagram.com"}

// IsSourceURL reports whether raw is an https address on one of SourceHosts:
// the only media addresses a crawled post may keep.
func IsSourceURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (&Service{Hosts: SourceHosts}).allowed(u) == nil
}

// extensions of the content types that are kept.
var extensions = map[string]string{
	"image/jpeg": "jpg", "image/png": "png", "image/webp": "webp", "image/gif": "gif",
	"video/mp4": "mp4", "video/webm": "webm", "video/quicktime": "mov",
}

// Service downloads crawled media into a Store and serves it back.
type Service struct {
	pool   *pgxpool.Pool
	store  Store
	logger *slog.Logger
	// HTTP downloads the files; Hosts are the hosts allowed (SourceHosts by default).
	HTTP  *http.Client
	Hosts []string
}

func NewService(pool *pgxpool.Pool, store Store, logger *slog.Logger) *Service {
	s := &Service{pool: pool, store: store, logger: logger, Hosts: SourceHosts}
	s.HTTP = &http.Client{
		Timeout: 5 * time.Minute,
		// A redirect may not lead out of the allowed hosts
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			return s.allowed(req.URL)
		},
	}
	return s
}

func (s *Service) allowed(u *url.URL) error {
	if u.Scheme != "https" {
		return fmt.Errorf("not an https address")
	}
	host := strings.ToLower(u.Hostname())
	for _, h := range s.Hosts {
		if host == h || strings.HasSuffix(host, "."+h) {
			return nil
		}
	}
	return fmt.Errorf("host %q is not a known media server", host)
}

// Result counts what one pass did.
type Result struct{ Stored, Failed int }

// RunOnce downloads the media of published posts not copied yet (at most
// BatchSize): a post gets our own copy once it is published, never before. A file that
// cannot be downloaded is counted as failed, its reason recorded, and tried
// again on a later pass, MaxAttempts times in all.
func (s *Service) RunOnce(ctx context.Context) (Result, error) {
	q := sqlc.New(s.pool)
	rows, err := q.ListMediaToStore(ctx, sqlc.ListMediaToStoreParams{MaxAttempts: MaxAttempts, MaxItems: BatchSize})
	if err != nil {
		return Result{}, err
	}
	var res Result
	for _, m := range rows {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		key, err := s.fetch(ctx, m.Src, m.Type)
		if err != nil {
			res.Failed++
			s.logger.WarnContext(ctx, "media not stored", "post", m.PostID, "media", m.ID, "err", err)
			if err := q.FailMediaStore(ctx, sqlc.FailMediaStoreParams{PostID: m.PostID, ID: m.ID, StoreError: ptr(err.Error())}); err != nil {
				return res, err
			}
			continue
		}
		// A video's poster is a plain image; the video is kept even without it
		var posterKey *string
		if m.Poster != nil && *m.Poster != "" {
			if k, err := s.fetch(ctx, *m.Poster, "image"); err == nil {
				posterKey = &k
			} else {
				s.logger.WarnContext(ctx, "poster not stored", "post", m.PostID, "media", m.ID, "err", err)
			}
		}
		if err := q.SetMediaStored(ctx, sqlc.SetMediaStoredParams{PostID: m.PostID, ID: m.ID, StoredKey: &key, StoredPosterKey: posterKey}); err != nil {
			return res, err
		}
		res.Stored++
	}
	logos, err := q.ListChannelLogosToStore(ctx, sqlc.ListChannelLogosToStoreParams{MaxAttempts: MaxAttempts, MaxItems: BatchSize})
	if err != nil {
		return res, err
	}
	for _, c := range logos {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		key, err := s.fetch(ctx, deref(c.Logo), "image")
		if err != nil {
			res.Failed++
			s.logger.WarnContext(ctx, "channel logo not stored", "channel", c.ID, "err", err)
			if err := q.FailChannelLogoStore(ctx, sqlc.FailChannelLogoStoreParams{ID: c.ID, LogoError: ptr(err.Error())}); err != nil {
				return res, err
			}
			continue
		}
		if err := q.SetChannelLogoStored(ctx, sqlc.SetChannelLogoStoredParams{ID: c.ID, StoredKey: &key}); err != nil {
			return res, err
		}
		res.Stored++
	}
	return res, nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// fetch downloads one file of the given kind ("image" or "video") into the
// store and returns its key.
func (s *Service) fetch(ctx context.Context, src, kind string) (string, error) {
	u, err := url.Parse(src)
	if err != nil {
		return "", fmt.Errorf("bad address")
	}
	if err := s.allowed(u); err != nil {
		return "", err
	}
	// A plain request for a public file: no cookies, no account.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the source answered %d", resp.StatusCode)
	}
	ctype, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	ext, ok := extensions[ctype]
	if !ok || !strings.HasPrefix(ctype, kind+"/") {
		return "", fmt.Errorf("not %s: content type %q", kind, ctype)
	}
	limit := int64(MaxImageBytes)
	if kind == "video" {
		limit = MaxVideoBytes
	}
	if resp.ContentLength > limit {
		return "", fmt.Errorf("too large: %d bytes", resp.ContentLength)
	}

	name := make([]byte, 16)
	if _, err := rand.Read(name); err != nil {
		return "", err
	}
	key := hex.EncodeToString(name) + "." + ext
	body := &capped{r: resp.Body, left: limit}
	if err := s.store.Put(ctx, key, body); err != nil {
		return "", err
	}
	if body.over {
		_ = s.store.Delete(ctx, key)
		return "", fmt.Errorf("too large: over %d bytes", limit)
	}
	return key, nil
}

// capped reads at most left bytes and notes when there was more.
type capped struct {
	r    io.Reader
	left int64
	over bool
}

func (c *capped) Read(p []byte) (int, error) {
	if c.left <= 0 {
		var one [1]byte
		if n, _ := c.r.Read(one[:]); n > 0 {
			c.over = true
		}
		return 0, io.EOF
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	return n, err
}

// Sweep deletes the files no media row points at any more (their post was
// deleted, e.g. 48 hours after it was rejected). It returns how many.
func (s *Service) Sweep(ctx context.Context) (int, error) {
	// Loop runs this between passes, never during one: no file is waiting to be recorded
	files, err := s.store.Keys(ctx)
	if err != nil {
		return 0, err
	}
	q := sqlc.New(s.pool)
	used, err := q.ListStoredMediaKeys(ctx)
	if err != nil {
		return 0, err
	}
	logos, err := q.ListStoredChannelLogoKeys(ctx)
	if err != nil {
		return 0, err
	}
	keep := make(map[string]bool, len(used)+len(logos))
	for _, k := range append(used, logos...) {
		if k != nil {
			keep[*k] = true
		}
	}
	n := 0
	for _, k := range files {
		if keep[k] {
			continue
		}
		if err := s.store.Delete(ctx, k); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// Loop stores new media every interval and sweeps every sweepEvery, until ctx
// is done. A failed pass is logged and the next one is tried as usual.
func Loop(ctx context.Context, svc *Service, every, sweepEvery time.Duration, logger *slog.Logger) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	sweep := time.NewTicker(sweepEvery)
	defer sweep.Stop()
	for {
		res, err := svc.RunOnce(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			logger.ErrorContext(ctx, "store media", "err", err)
		case res.Stored+res.Failed > 0:
			logger.InfoContext(ctx, "media stored", "stored", res.Stored, "failed", res.Failed)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-sweep.C:
			if n, err := svc.Sweep(ctx); err != nil && ctx.Err() == nil {
				logger.ErrorContext(ctx, "sweep media", "err", err)
			} else if n > 0 {
				logger.InfoContext(ctx, "media swept", "files", n)
			}
		}
	}
}

func ptr[T any](v T) *T { return &v }
