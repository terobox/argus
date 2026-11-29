package alert

import "strings"

// redactURL removes a webhook URL from a transport error. net/http embeds the
// request URL in *url.Error, and a Discord webhook URL contains its secret
// token; without this the token would end up in server logs and in the
// test-notification API response.
func redactURL(err error, raw string) string {
	if raw == "" {
		return err.Error()
	}
	return strings.ReplaceAll(err.Error(), raw, "<webhook>")
}
