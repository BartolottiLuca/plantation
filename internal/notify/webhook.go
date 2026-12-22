package notify

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

var (
	webhookHosts = map[string]bool{
		"discord.com": true, "ptb.discord.com": true, "canary.discord.com": true,
		"discordapp.com": true, "ptb.discordapp.com": true, "canary.discordapp.com": true,
	}
	webhookPath = regexp.MustCompile(`^/api(/v[0-9]{1,3})?/webhooks/[0-9]+/[A-Za-z0-9_-]+$`)
	threadID    = regexp.MustCompile(`^[0-9]+$`)
)

// ParseWebhook returns the Discord webhook URL to store for raw. It is the only
// gate between what a person types and a request this server makes, so it
// matches what is allowed (SPEC §10.3) and rebuilds the URL from the parts it
// checked. Its error never quotes raw, which may be a live secret.
func ParseWebhook(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("enter a Discord webhook URL")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("this is not a URL")
	}
	if u.Scheme != "https" {
		return "", errors.New("a Discord webhook URL starts with https://")
	}
	host := strings.ToLower(u.Host)
	if u.User != nil || !webhookHosts[host] {
		return "", errors.New("the URL must be on discord.com")
	}
	if !webhookPath.MatchString(u.EscapedPath()) {
		return "", errors.New("the URL must look like https://discord.com/api/webhooks/…/…")
	}
	out := "https://" + host + u.EscapedPath()
	if u.Fragment != "" {
		return "", errors.New("the URL has something after # that a webhook does not need")
	}
	if u.RawQuery == "" {
		return out, nil
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q) != 1 || len(q["thread_id"]) != 1 || !threadID.MatchString(q.Get("thread_id")) {
		return "", errors.New("the only addition a webhook URL can have is ?thread_id= and a number")
	}
	return out + "?thread_id=" + q.Get("thread_id"), nil
}
