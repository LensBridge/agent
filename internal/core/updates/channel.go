package updates

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/LensBridge/agent/internal/core/mbu"
)

// Release channel timings (docs/architecture.md, section 9.4). They are
// fields on the Scheduler (set from these in New) so tests can shrink them.
const (
	ChannelFirstDelay = 2 * time.Minute
	ChannelInterval   = 6 * time.Hour
	// ChannelRetry is the first retry after a failed channel check. It
	// doubles on each failure, up to ChannelInterval.
	ChannelRetry = 5 * time.Minute
	// ChannelTimeout bounds one fetch of a channel file, which is a few
	// hundred bytes: a request that has had no answer by then is stuck.
	ChannelTimeout = 30 * time.Second

	// maxChannelBytes bounds a channel pointer file.
	maxChannelBytes = 1 << 20
	// maxPackage is the largest package the board will download.
	maxPackage = mbu.MaxPackageBytes
)

// Channel is a release channel pointer file (section 9.4). It is only a
// pointer: the package it names is verified against the release keys and the
// monotonic rules like any other, so a tampered channel can at worst make the
// board download a file and refuse it.
type Channel struct {
	Version string `json:"version"`
	URL     string `json:"url"`
	SHA256  string `json:"sha256"`
	Bytes   int64  `json:"bytes"`
}

var sha256HexRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// channelLoop checks the release channels on schedule until ctx ends. Nothing
// here needs the board to be enrolled: the channels are public files, and
// what they point at is verified against the release keys like any package.
func (s *Scheduler) channelLoop(ctx context.Context) {
	if !sleep(ctx, s.channelFirstDelay) {
		return
	}
	retry := s.channelRetry
	for {
		err := s.CheckChannels(ctx)
		if ctx.Err() != nil {
			return
		}
		s.CheckDone(err)
		wait := s.channelInterval
		if err != nil {
			// A failed check is usually the network: try again soon rather
			// than leave the board reporting the failure for hours.
			wait, retry = retry, min(retry*2, s.channelInterval)
			s.log.Warn("release channel check failed", "err", err, "retryIn", wait)
		} else {
			retry = s.channelRetry
		}
		if !sleep(ctx, wait+jitter(wait)) {
			return
		}
	}
}

// CheckChannels checks the agent channel, then the app channel, and hands
// anything newer to the update scheduler, which installs it in the board's
// quiet window. The agent goes first because an app release may need a newer
// local API than the running agent serves: the scheduler only holds such an
// app when a new enough agent is waiting with it.
func (s *Scheduler) CheckChannels(ctx context.Context) error {
	var errs []error
	if u := s.d.AgentChannel; u != "" {
		if err := s.checkChannel(ctx, mbu.TypeAgent, u); err != nil {
			errs = append(errs, fmt.Errorf("agent channel: %w", err))
		}
	}
	if u := s.d.AppChannel; u != "" {
		if err := s.checkChannel(ctx, mbu.TypeApp, u); err != nil {
			errs = append(errs, fmt.Errorf("app channel: %w", err))
		}
	}
	return errors.Join(errs...)
}

// checkChannel fetches one channel and, if it points at something newer than
// what is installed or already waiting, downloads it and offers it to the
// scheduler.
func (s *Scheduler) checkChannel(ctx context.Context, kind mbu.Type, channelURL string) error {
	ch, err := s.fetchChannel(ctx, channelURL)
	if err != nil {
		return err
	}

	var installed string
	switch kind {
	case mbu.TypeApp:
		st, err := s.d.Layout.State().Load()
		if err != nil {
			return err
		}
		installed = st.AppVersion
	case mbu.TypeAgent:
		installed = s.d.AgentVersion
		if !mbu.ValidVersion(installed) {
			// An unversioned local build ("dev") sorts before every
			// release, so it would be replaced by the first channel check.
			// Someone running one on a board wants to keep it. A versioned
			// development build (X.Y.Z-dev.N) does follow the channel: the
			// X.Y.Z release it leads up to replaces it.
			s.log.Info("not following the agent channel: this is a development build", "version", installed)
			return nil
		}
		st, err := s.d.Layout.State().Load()
		if err != nil {
			return err
		}
		if st.AgentRejected(ch.Version) {
			s.log.Info("agent channel offers a version that failed on this board before; skipping", "version", ch.Version)
			return nil
		}
	}
	if mbu.CompareVersions(ch.Version, installed) <= 0 {
		s.log.Debug("release channel: up to date", "type", kind, "installed", installed, "channel", ch.Version)
		return nil
	}
	if waiting := s.Pending(kind); waiting != "" && mbu.CompareVersions(ch.Version, waiting) <= 0 {
		s.log.Debug("release channel: already waiting to install", "type", kind, "version", waiting)
		return nil
	}
	s.log.Info("release channel offers an update", "type", kind, "installed", installed, "version", ch.Version)

	pkgURL, err := resolve(channelURL, ch.URL)
	if err != nil {
		return err
	}
	dir, err := s.downloadDir()
	if err != nil {
		return err
	}
	defer removeAll(dir)
	file := filepath.Join(dir, fmt.Sprintf("musallahboard-%s-%s.mbu", kind, ch.Version))
	if err := s.download(ctx, pkgURL, file, ch); err != nil {
		return err
	}
	return s.Offer(file)
}

func (s *Scheduler) fetchChannel(ctx context.Context, channelURL string) (*Channel, error) {
	raw, err := s.fetchChannelFile(ctx, channelURL)
	if err != nil && ctx.Err() == nil && !errors.As(err, new(statusError)) {
		// No answer at all: the pooled connection may be dead. Drop it and
		// try once more on a fresh one.
		s.log.Info("release channel fetch failed; retrying on a new connection", "url", channelURL, "err", err)
		s.client.CloseIdleConnections()
		raw, err = s.fetchChannelFile(ctx, channelURL)
	}
	if err != nil {
		return nil, err
	}
	if len(raw) > maxChannelBytes {
		return nil, fmt.Errorf("channel file is larger than %d KiB", maxChannelBytes>>10)
	}
	var ch Channel
	if err := json.Unmarshal(raw, &ch); err != nil {
		return nil, fmt.Errorf("channel file is not valid JSON: %w", err)
	}
	ch.SHA256 = strings.ToLower(ch.SHA256)
	switch {
	case !mbu.ValidReleaseVersion(ch.Version):
		// Channels carry releases only; a -dev build is pushed by hand.
		return nil, fmt.Errorf("channel version %q is not MAJOR.MINOR.PATCH", ch.Version)
	case ch.URL == "":
		return nil, fmt.Errorf("channel has no url")
	case !sha256HexRE.MatchString(ch.SHA256):
		return nil, fmt.Errorf("channel sha256 is malformed")
	case ch.Bytes <= 0 || ch.Bytes > maxPackage:
		return nil, fmt.Errorf("channel bytes %d is not a valid package size", ch.Bytes)
	}
	return &ch, nil
}

// statusError is a channel server that answered, but not with the file.
type statusError int

func (e statusError) Error() string { return fmt.Sprintf("channel returned %d", int(e)) }

// fetchChannelFile makes one bounded attempt at a channel file.
func (s *Scheduler) fetchChannelFile(ctx context.Context, channelURL string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, s.channelTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, channelURL, nil)
	if err != nil {
		return nil, fmt.Errorf("bad channel URL: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, statusError(resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxChannelBytes+1))
}

// download fetches the package and checks its size and hash against the
// channel before anything else looks at it.
func (s *Scheduler) download(ctx context.Context, pkgURL, file string, ch *Channel) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pkgURL, nil)
	if err != nil {
		return err
	}
	resp, err := s.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("package download returned %d", resp.StatusCode)
	}
	h := sha256.New()
	n, err := saveCapped(file, resp.Body, ch.Bytes, h)
	if err != nil {
		if err == errTooLarge {
			return fmt.Errorf("package is larger than the %d bytes the channel promised", ch.Bytes)
		}
		return fmt.Errorf("package download failed: %w", err)
	}
	if n != ch.Bytes {
		removeAll(file)
		return fmt.Errorf("package is %d bytes but the channel says %d", n, ch.Bytes)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != ch.SHA256 {
		removeAll(file)
		return fmt.Errorf("package SHA-256 does not match the channel (got %s)", got)
	}
	return nil
}

// resolve lets a channel give its url relative to the channel file.
func resolve(base, ref string) (string, error) {
	b, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	r, err := url.Parse(ref)
	if err != nil {
		return "", fmt.Errorf("channel url is not a URL: %w", err)
	}
	u := b.ResolveReference(r)
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", fmt.Errorf("channel url scheme %q is not http(s)", u.Scheme)
	}
	return u.String(), nil
}

func (s *Scheduler) do(req *http.Request) (*http.Response, error) {
	req.Header.Set("User-Agent", "musallahboard-agent/"+s.d.AgentVersion)
	return s.client.Do(req)
}

// downloadPrefix names the hidden inbox directories downloads are made in.
// The inbox runner ignores hidden entries, so a half-written package is never
// picked up, and they are on the same filesystem as the updates directory.
const downloadPrefix = ".channel-"

func (s *Scheduler) downloadDir() (string, error) {
	inbox := s.d.Layout.Inbox()
	if err := os.MkdirAll(inbox, 0o770); err != nil {
		return "", err
	}
	return os.MkdirTemp(inbox, downloadPrefix)
}

// cleanStaleDownloads removes download directories a previous run left
// behind when it was killed mid-download.
func (s *Scheduler) cleanStaleDownloads() {
	matches, _ := filepath.Glob(filepath.Join(s.d.Layout.Inbox(), downloadPrefix+"*"))
	for _, m := range matches {
		os.RemoveAll(m)
	}
}

var errTooLarge = fmt.Errorf("the download is larger than %d MiB, the most a package may be", maxPackage>>20)

// saveCapped streams r into a new file at path, reading at most limit bytes;
// anything longer is errTooLarge and the file is removed. Every byte is also
// hashed into h.
func saveCapped(path string, r io.Reader, limit int64, h hash.Hash) (int64, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return 0, err
	}
	// One byte past the limit tells "exactly at the limit" from "too big".
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(r, limit+1))
	if err == nil && n > limit {
		err = errTooLarge
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
	}
	return n, err
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func jitter(b time.Duration) time.Duration {
	if b < 4 {
		return 0
	}
	return time.Duration(rand.Int63n(int64(b / 4)))
}

func removeAll(p string) { _ = os.RemoveAll(p) }
