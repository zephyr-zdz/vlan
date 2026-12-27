// Package upnp asks the router of the local network to open a port, with the part of
// "UPnP Internet Gateway Device" that this takes.
package upnp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	maxReply = 1 << 18
	// description is what the router shows for an open port.
	description = "vlan"

	search = "M-SEARCH * HTTP/1.1\r\n" +
		"HOST: 239.255.255.250:1900\r\n" +
		"MAN: \"ssdp:discover\"\r\n" +
		"MX: 1\r\n" +
		"ST: urn:schemas-upnp-org:device:InternetGatewayDevice:1\r\n\r\n"

	servicePrefix = "urn:schemas-upnp-org:service:"
)

var group = netip.MustParseAddrPort("239.255.255.250:1900")

// Router is a router that offers to open ports.
type Router struct {
	Name    string
	service string // type of the service that manages the ports
	control string // its URL
	client  *http.Client
}

// Find searches the local network for a router, for at most three seconds. It returns
// nil if there is none.
func Find(ctx context.Context) *Router {
	to := []netip.AddrPort{group}
	// Firewalls of Linux often drop the answers to a multicast, but not those to a packet
	// for the router itself. The file does not exist on other systems, which do not need it.
	table, _ := os.ReadFile("/proc/net/route")
	for _, gateway := range gateways(string(table)) {
		to = append(to, netip.AddrPortFrom(gateway, group.Port()))
	}
	return find(ctx, to...)
}

// gateways returns the routers of default routes in the format of /proc/net/route.
func gateways(table string) []netip.Addr {
	var found []netip.Addr
	for line := range strings.Lines(table) {
		fields := strings.Fields(line) // interface, destination, gateway and more
		if len(fields) < 3 || fields[1] != "00000000" {
			continue
		}
		raw, err := strconv.ParseUint(fields[2], 16, 32)
		if err != nil {
			continue
		}
		var ip [4]byte
		binary.NativeEndian.PutUint32(ip[:], uint32(raw))
		if a := netip.AddrFrom4(ip); a.IsPrivate() && !slices.Contains(found, a) {
			found = append(found, a)
		}
	}
	return found
}

func find(ctx context.Context, to ...netip.AddrPort) *Router {
	conn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return nil
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.SetReadDeadline(time.Unix(1, 0)) })()
	buf := make([]byte, 4096)
	for range 2 {
		for _, addr := range to {
			conn.WriteToUDPAddrPort([]byte(search), addr) // a failure shows as no answer
		}
		conn.SetReadDeadline(time.Now().Add(1500 * time.Millisecond))
		for ctx.Err() == nil {
			size, src, err := conn.ReadFromUDPAddrPort(buf)
			if err != nil {
				break
			}
			location, ok := parseAnswer(buf[:size], src.Addr().Unmap())
			if !ok {
				continue
			}
			if router := describe(ctx, location); router != nil {
				return router
			}
		}
	}
	return nil
}

// parseAnswer returns the URL in an answer to the search. It has to be on the device
// that answered: nobody in the network may send this machine elsewhere.
func parseAnswer(packet []byte, from netip.Addr) (*url.URL, bool) {
	response, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(packet)), nil)
	if err != nil {
		return nil, false
	}
	response.Body.Close()
	u, err := url.Parse(response.Header.Get("Location"))
	if err != nil || u.Scheme != "http" {
		return nil, false
	}
	host, err := netip.ParseAddr(u.Hostname())
	return u, err == nil && host == from
}

type device struct {
	Name     string `xml:"friendlyName"`
	Services []struct {
		Type    string `xml:"serviceType"`
		Control string `xml:"controlURL"`
	} `xml:"serviceList>service"`
	Devices []device `xml:"deviceList>device"`
}

// connection returns the type and URL of the service that manages the ports.
func (d device) connection() (service, control string) {
	for _, s := range d.Services {
		if strings.HasPrefix(s.Type, servicePrefix+"WANIPConnection:") || strings.HasPrefix(s.Type, servicePrefix+"WANPPPConnection:") {
			return s.Type, s.Control
		}
	}
	for _, inner := range d.Devices {
		if service, control := inner.connection(); service != "" {
			return service, control
		}
	}
	return "", ""
}

func describe(ctx context.Context, location *url.URL) *Router {
	r := &Router{client: &http.Client{
		Timeout:       3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     &http.Transport{DisableKeepAlives: true}, // no proxy, which could not reach the router
	}}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, location.String(), nil)
	if err != nil {
		return nil
	}
	text, status, err := r.do(request)
	var root struct {
		Device device `xml:"device"`
	}
	if err != nil || status != http.StatusOK || xml.Unmarshal(text, &root) != nil {
		return nil
	}
	service, control := root.Device.connection()
	target, err := location.Parse(control)
	if service == "" || err != nil || target.Host != location.Host || target.Scheme != location.Scheme {
		return nil
	}
	r.Name, r.service, r.control = printable(root.Device.Name), service, target.String()
	return r
}

func (r *Router) do(request *http.Request) ([]byte, int, error) {
	response, err := r.client.Do(request)
	if err != nil {
		return nil, 0, err
	}
	defer response.Body.Close()
	text, err := io.ReadAll(io.LimitReader(response.Body, maxReply))
	return text, response.StatusCode, err
}

// Error is the refusal of a router.
type Error struct {
	Code int
	Text string
}

func (e *Error) Error() string { return fmt.Sprintf("the router refused: %s (%d)", e.Text, e.Code) }

// Codes of errors.
const (
	noSuchEntry = 714
	conflict    = 718
)

type argument struct{ name, value string }

// call runs an action of the router and decodes the body of the answer.
func (r *Router) call(ctx context.Context, action string, answer any, arguments ...argument) error {
	var body strings.Builder
	escape := func(text string) { xml.EscapeText(&body, []byte(text)) } // never fails
	body.WriteString(`<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" ` +
		`s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body><u:` + action + ` xmlns:u="`)
	escape(r.service)
	body.WriteString(`">`)
	for _, a := range arguments {
		body.WriteString("<" + a.name + ">")
		escape(a.value)
		body.WriteString("</" + a.name + ">")
	}
	body.WriteString(`</u:` + action + `></s:Body></s:Envelope>`)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, r.control, strings.NewReader(body.String()))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
	request.Header.Set("SOAPAction", `"`+r.service+`#`+action+`"`)
	text, status, err := r.do(request)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		var fault struct {
			Code int    `xml:"Body>Fault>detail>UPnPError>errorCode"`
			Text string `xml:"Body>Fault>detail>UPnPError>errorDescription"`
		}
		if xml.Unmarshal(text, &fault) == nil && fault.Code != 0 {
			return &Error{fault.Code, printable(fault.Text)}
		}
		return fmt.Errorf("the router answered with status %d", status)
	}
	if answer == nil {
		return nil
	}
	return xml.Unmarshal(text, answer)
}

// External returns the address of the router towards the internet. If the internet sees
// another one, there is a second NAT behind the router.
func (r *Router) External(ctx context.Context) (netip.Addr, error) {
	var answer struct {
		Address string `xml:"Body>GetExternalIPAddressResponse>NewExternalIPAddress"`
	}
	if err := r.call(ctx, "GetExternalIPAddress", &answer); err != nil {
		return netip.Addr{}, err
	}
	return netip.ParseAddr(strings.TrimSpace(answer.Address))
}

// self returns the address of this machine in the network of the router.
func (r *Router) self() (netip.Addr, error) {
	u, err := url.Parse(r.control)
	if err != nil {
		return netip.Addr{}, err
	}
	conn, err := net.Dial("udp4", net.JoinHostPort(u.Hostname(), "1900")) // sends nothing
	if err != nil {
		return netip.Addr{}, err
	}
	defer conn.Close()
	return conn.LocalAddr().(*net.UDPAddr).AddrPort().Addr().Unmap(), nil
}

func number(n int) string { return strconv.Itoa(n) }

// errTaken says that the external port leads to another device or program.
var errTaken = errors.New("the port is taken")

// checkMapping reports errTaken if another client owns this UDP mapping.
func (r *Router) checkMapping(ctx context.Context, key []argument, self netip.Addr, internal uint16) error {
	// Some routers would silently take the port away from the other device.
	var entry struct {
		Client string `xml:"Body>GetSpecificPortMappingEntryResponse>NewInternalClient"`
		Port   int    `xml:"Body>GetSpecificPortMappingEntryResponse>NewInternalPort"`
	}
	err := r.call(ctx, "GetSpecificPortMappingEntry", &entry, key...)
	if err == nil && (strings.TrimSpace(entry.Client) != self.String() || entry.Port != int(internal)) {
		return errTaken
	}
	return err
}

// open makes the UDP port external of the router lead to the port internal of this
// machine for some time. Repeating it extends the time.
func (r *Router) open(ctx context.Context, external, internal uint16, lease time.Duration) error {
	self, err := r.self()
	if err != nil {
		return err
	}
	key := []argument{{"NewRemoteHost", ""}, {"NewExternalPort", number(int(external))}, {"NewProtocol", "UDP"}}
	err = r.checkMapping(ctx, key, self, internal)
	var refusal *Error
	if err != nil && !errors.As(err, &refusal) {
		return err
	}
	err = r.call(ctx, "AddPortMapping", nil, append(key,
		argument{"NewInternalPort", number(int(internal))},
		argument{"NewInternalClient", self.String()},
		argument{"NewEnabled", "1"},
		argument{"NewPortMappingDescription", description},
		argument{"NewLeaseDuration", number(int(lease / time.Second))})...)
	if errors.As(err, &refusal) && refusal.Code == conflict {
		return errTaken
	}
	return err
}

// close only removes a mapping that still points to our socket.
func (r *Router) close(ctx context.Context, external, internal uint16) error {
	self, err := r.self()
	if err != nil {
		return err
	}
	key := []argument{{"NewRemoteHost", ""}, {"NewExternalPort", number(int(external))}, {"NewProtocol", "UDP"}}
	if err = r.checkMapping(ctx, key, self, internal); err == nil {
		err = r.call(ctx, "DeletePortMapping", nil, key...)
	}
	var refusal *Error
	if errors.As(err, &refusal) && refusal.Code == noSuchEntry {
		return nil
	}
	return err
}

// printable returns the text without what could confuse a terminal.
func printable(text string) string {
	text = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(text))
	if runes := []rune(text); len(runes) > 60 {
		text = string(runes[:60])
	}
	return text
}
