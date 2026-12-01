package homekitcontroller

import (
	"bufio"
	"strings"
	"testing"
)

func TestReadHAPHTTPMessageRejectsOversizedBodies(t *testing.T) {
	t.Run("content_length", func(t *testing.T) {
		raw := "HTTP/1.1 200 OK\r\nContent-Length: 999999999\r\n\r\n"
		if _, err := readHAPHTTPMessage(bufio.NewReader(strings.NewReader(raw))); err == nil {
			t.Fatal("expected error for oversized Content-Length")
		}
	})

	t.Run("chunked", func(t *testing.T) {
		raw := "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\nffffffff\r\n"
		if _, err := readHAPHTTPMessage(bufio.NewReader(strings.NewReader(raw))); err == nil {
			t.Fatal("expected error for oversized chunk size")
		}
	})
}
