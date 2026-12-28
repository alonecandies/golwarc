package crawlers

import (
	"bytes"
	"crypto/tls"
	"io"
	"net/http"
	"unicode/utf8"

	"golang.org/x/net/html/charset"
)

// readUTF8 reads a page and converts it to UTF-8. The Content-Type header, a byte
// order mark or the page itself name the charset.
func readUTF8(body io.Reader, contentType string) ([]byte, error) {
	page, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	encoding, name, certain := charset.DetermineEncoding(page, contentType)
	// Windows-1252 is also the answer if nothing names a charset and the page starts
	// with ASCII
	if name == "windows-1252" && !certain && mostlyUTF8(page) {
		return bytes.ToValidUTF8(page, []byte(string(utf8.RuneError))), nil
	}
	return encoding.NewDecoder().Bytes(page)
}

// mostlyUTF8 tells UTF-8 from a one-byte charset, whose letters hardly ever form valid
// sequences. A text that was cut in the middle of a character is still UTF-8.
func mostlyUTF8(page []byte) bool {
	valid, invalid := 0, 0
	for len(page) > 0 {
		r, size := utf8.DecodeRune(page)
		page = page[size:]
		if size > 1 {
			valid++
		} else if r == utf8.RuneError {
			invalid++
			for len(page) > 0 && !utf8.RuneStart(page[0]) { // The rest of a cut character
				page = page[1:]
			}
		}
	}
	return valid >= invalid
}

// utf8Transport loads pages and converts them to UTF-8
type utf8Transport struct{}

func (utf8Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	original := resp.Body
	defer func() {
		_ = original.Close() // Error intentionally ignored on close
	}()

	page, err := readUTF8(original, resp.Header.Get("Content-Type"))
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(page))
	return resp, nil
}

// newUTF8Transport returns a utf8Transport for code that only takes an http.Transport
func newUTF8Transport() *http.Transport {
	// The empty map keeps HTTP/2 from claiming https; http.DefaultTransport handles it
	transport := &http.Transport{TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{}}
	transport.RegisterProtocol("http", utf8Transport{})
	transport.RegisterProtocol("https", utf8Transport{})
	return transport
}
