// Package mailbox is the client of the Worker in worker/, through which nodes tell each
// other their addresses while the server is down. See docs/design.md, section 6.
package mailbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

const (
	// maxURL keeps the answer of the server, which contains the URL, within one packet.
	maxURL = 120
	// minSecret is the least length of the path, which keeps strangers out.
	minSecret = 20

	timeout  = 10 * time.Second
	maxReply = 1 << 20
)

// Request leaves messages in the mailbox and fetches those for this node.
type Request struct {
	// Token shows that later requests come from the same node, so that nobody else can
	// replace its messages.
	Token []byte `json:"token"`
	For   string `json:"for"` // ID of this node
	// Messages replaces all earlier messages of this node, by the ID of the recipient.
	// Without any, the earlier ones stay.
	Messages map[string][]byte `json:"messages,omitempty"`
}

// Reply is the answer to a Request.
type Reply struct {
	Stored   bool     `json:"stored"` // the mailbox has messages from this node
	Messages [][]byte `json:"messages"`
}

// ID returns the name of a node in the mailbox. It tells the operator of the mailbox
// nothing but that it is the same node as before.
func ID(mailbox string, node wire.Key) string {
	sum := sha256.Sum256([]byte("vlan mailbox id\x00" + mailbox + "\x00" + string(node[:])))
	return base64.RawURLEncoding.EncodeToString(sum[:16])
}

// Token returns the token of a node for a mailbox.
func Token(mailbox string, id *wire.Identity) []byte {
	return id.Derive("vlan mailbox token\x00" + mailbox)
}

// Check reports what is wrong with the URL of a mailbox.
func Check(mailbox string) error {
	u, err := url.Parse(mailbox)
	switch {
	case err != nil:
		return errors.New("the mailbox is not a valid URL")
	case u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "":
		return errors.New("the mailbox must be a URL such as https://HOST/SECRET")
	case len(mailbox) > maxURL:
		return fmt.Errorf("the URL of the mailbox has more than %d bytes", maxURL)
	case len(strings.Trim(u.Path, "/")) < minSecret:
		return fmt.Errorf("the secret at the end of the mailbox URL must have at least %d characters", minSecret)
	}
	return nil
}

// client does not follow redirects: the messages are for this mailbox only.
var client = &http.Client{
	Timeout:       timeout,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Exchange sends a request to a mailbox. Errors do not contain the secret in the URL.
func Exchange(ctx context.Context, mailbox string, r Request) (Reply, error) {
	var reply Reply
	body, err := json.Marshal(r)
	if err != nil {
		return reply, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, mailbox, bytes.NewReader(body))
	if err != nil {
		return reply, errors.New("the mailbox is not a valid URL")
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "vlan")
	response, err := client.Do(request)
	if err != nil {
		var wrapped *url.Error
		if errors.As(err, &wrapped) {
			err = wrapped.Err
		}
		return reply, fmt.Errorf("mailbox: %w", err)
	}
	defer response.Body.Close()
	text, err := io.ReadAll(io.LimitReader(response.Body, maxReply))
	if err != nil {
		return reply, fmt.Errorf("mailbox: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return reply, fmt.Errorf("the mailbox answered with status %d", response.StatusCode)
	}
	if err := json.Unmarshal(text, &reply); err != nil {
		return reply, fmt.Errorf("mailbox: %w", err)
	}
	return reply, nil
}
