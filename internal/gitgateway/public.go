package gitgateway

import (
	"context"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// PublicChecker says whether a repository can be fetched by anyone. A host
// that has public = true allows fetching a repository that is not listed only
// when this says yes. host is the SSH host name, without the port, and
// repository is the checked, normalised name.
type PublicChecker interface {
	IsPublic(ctx context.Context, host, repository string) bool
}

const (
	publicYesTTL = 10 * time.Minute
	publicNoTTL  = time.Minute
	publicMax    = 1024
	publicType   = "application/x-git-upload-pack-advertisement"
)

// HTTPPublicChecker asks the forge over HTTPS with no credential: it fetches
// https://<host>/<repository>.git/info/refs?service=git-upload-pack. Only a
// 200 with the git content type is a yes. A redirect to another host or
// scheme, an error, a timeout and everything else is a no. A fetch that works
// with the user's key proves nothing about this, so the key is never used.
type HTTPPublicChecker struct {
	// Client is used for the request. Its CheckRedirect is replaced by one
	// that refuses another host. A nil Client makes one with a ten second
	// timeout, no proxy and no cookies.
	Client *http.Client
	// Now is the clock for the cache. Nil means time.Now.
	Now func() time.Time

	once  sync.Once
	mu    sync.Mutex
	cache map[string]publicEntry
}

type publicEntry struct {
	public  bool
	expires time.Time
}

func (c *HTTPPublicChecker) init() {
	c.once.Do(func() {
		c.cache = make(map[string]publicEntry)
		if c.Client == nil {
			tr := http.DefaultTransport.(*http.Transport).Clone()
			tr.Proxy = nil
			c.Client = &http.Client{Transport: tr, Timeout: 10 * time.Second}
		} else {
			cp := *c.Client
			c.Client = &cp
		}
		c.Client.Jar = nil
		c.Client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 || req.URL.Scheme != "https" || !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
				return http.ErrUseLastResponse
			}
			return nil
		}
		if c.Now == nil {
			c.Now = time.Now
		}
	})
}

// IsPublic implements PublicChecker.
func (c *HTTPPublicChecker) IsPublic(ctx context.Context, host, repository string) bool {
	c.init()
	key := strings.ToLower(host) + "/" + repository
	now := c.Now()
	c.mu.Lock()
	if e, ok := c.cache[key]; ok && now.Before(e.expires) {
		c.mu.Unlock()
		return e.public
	}
	c.mu.Unlock()

	public := c.fetch(ctx, host, repository)

	ttl := publicNoTTL
	if public {
		ttl = publicYesTTL
	}
	c.mu.Lock()
	if len(c.cache) >= publicMax {
		clear(c.cache)
	}
	c.cache[key] = publicEntry{public: public, expires: now.Add(ttl)}
	c.mu.Unlock()
	return public
}

func (c *HTTPPublicChecker) fetch(ctx context.Context, host, repository string) bool {
	h := host
	if strings.Contains(h, ":") {
		h = "[" + h + "]"
	}
	u := url.URL{Scheme: "https", Host: h, Path: "/" + repository + ".git/info/refs", RawQuery: "service=git-upload-pack"}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", "ccodolo-git-gateway")
	resp, err := c.Client.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	mt, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	return err == nil && mt == publicType
}
