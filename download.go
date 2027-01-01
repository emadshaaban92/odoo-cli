package main

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// A header, not ?private_token=, so that the token stays out of server logs
// and error messages.
const tokenHeader = "Private-Token"

const maxAttempts = 6

// firstDelay is the wait before the second attempt. It doubles each time.
var firstDelay = 2 * time.Second

var client = &http.Client{
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 20 * time.Second}).DialContext,
		TLSHandshakeTimeout:   20 * time.Second,
		ResponseHeaderTimeout: 2 * time.Minute, // GitLab builds the archive first
		DisableCompression:    true,
		ForceAttemptHTTP2:     true,
	},
	// Go repeats custom headers after a redirect, so drop the token by hand
	// when GitLab sends us to another server, such as its object storage.
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		first := via[0].URL
		if req.URL.Host != first.Host || req.URL.Scheme != first.Scheme {
			req.Header.Del(tokenHeader)
		}
		return nil
	},
}

// permanentError is one that trying again won't fix.
type permanentError struct{ error }

// download saves a zip archive to file, trying again when the network or the
// server fails.
func download(ctx context.Context, address, token, file string) error {
	delay := firstDelay
	for attempt := 1; ; attempt++ {
		err := downloadOnce(ctx, address, token, file)
		if err == nil {
			return nil
		}
		var permanent permanentError
		if errors.As(err, &permanent) || attempt == maxAttempts || ctx.Err() != nil {
			return fmt.Errorf("%s: %w", withoutQuery(address), err)
		}
		fmt.Fprintf(os.Stderr, "%s: %v. Trying again in %s (%d of %d)\n",
			withoutQuery(address), err, delay, attempt+1, maxAttempts)
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ctx.Err()
		}
		delay *= 2
	}
}

func downloadOnce(ctx context.Context, address, token, file string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return permanentError{errors.New("bad address")}
	}
	req.Header.Set("User-Agent", "odoo-cli/"+version)
	if token != "" {
		req.Header.Set(tokenHeader, token)
	}

	resp, err := client.Do(req)
	if err != nil {
		// url.Error repeats the address, with any secret in its query.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("the server answered %s", resp.Status)
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
			return err
		}
		return permanentError{fmt.Errorf("%w. %s", err, accessHint(token))}
	}

	out, err := os.Create(file)
	if err != nil {
		return permanentError{err}
	}
	defer out.Close()
	n, err := io.Copy(out, resp.Body)
	if err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return permanentError{err}
	}

	archive, err := zip.OpenReader(file)
	if err != nil {
		kind := resp.Header.Get("Content-Type")
		if strings.Contains(kind, "zip") || strings.Contains(kind, "octet-stream") {
			return fmt.Errorf("the zip file is damaged (%d bytes)", n)
		}
		// A private GitLab repository answers with its sign-in page.
		return permanentError{fmt.Errorf("got %q instead of a zip file. %s", kind, accessHint(token))}
	}
	return archive.Close()
}

func accessHint(token string) string {
	if token != "" {
		return "Check the owner, repo and ref, and that GITLAB_TOKEN can read this repository"
	}
	return "Check the owner, repo and ref. A private GitLab repository also needs private: true and GITLAB_TOKEN"
}
