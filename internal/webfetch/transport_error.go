package webfetch

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
)

// These names are part of the model-facing web_fetch result. Keep addresses,
// signed URLs, response headers and peer-supplied error text out of that field.
type transportCause string

func (c transportCause) Error() string { return string(c) }

func transportErrorName(err error) string {
	var cause transportCause
	var timeout net.Error
	var dns *net.DNSError
	var verification *tls.CertificateVerificationError
	var protocol *http.ProtocolError
	switch {
	case errors.As(err, &cause):
		return cause.Error()
	case errors.Is(err, context.Canceled):
		return "Canceled"
	case errors.As(err, &timeout) && timeout.Timeout():
		return "Timeout"
	case errors.As(err, &dns) && dns.IsNotFound:
		return "UnknownHostName"
	case errors.As(err, &dns):
		return "NameServerFailure"
	case errors.As(err, &verification):
		return "CertificateVerificationFailed"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "ConnectionRefused"
	case errors.Is(err, syscall.ECONNRESET):
		return "ConnectionResetByPeer"
	case errors.Is(err, syscall.ENETUNREACH):
		return "NetworkUnreachable"
	case errors.Is(err, syscall.EHOSTUNREACH):
		return "HostUnreachable"
	case errors.Is(err, syscall.EPIPE):
		return "BrokenPipe"
	case errors.Is(err, errNonPublic):
		return "NonPublicAddress"
	case errors.Is(err, errUnsupportedScheme):
		return "UnsupportedScheme"
	case errors.Is(err, errURLTooLong):
		return "UrlTooLong"
	case errors.Is(err, errCredentialed):
		return "CredentialedUrl"
	case errors.Is(err, errMalformed):
		return "MalformedLocation"
	case errors.Is(err, errBodyTooLarge):
		return "BodyTooLarge"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "UnexpectedClose"
	case errors.Is(err, io.EOF):
		return "EndOfStream"
	case errors.As(err, &protocol):
		return "InvalidHttpResponse"
	}
	// net/http exposes several response parsing failures as untyped errors.
	switch msg := err.Error(); {
	case strings.Contains(msg, "message cannot contain multiple Content-Length headers"):
		return "AmbiguousHttpFraming"
	case strings.Contains(msg, "response headers exceeded"):
		return "HttpHeadersOversize"
	case strings.Contains(msg, "unsupported transfer encoding"):
		return "UnsupportedTransferEncoding"
	case strings.Contains(msg, "malformed HTTP"), strings.Contains(msg, "malformed MIME header"), strings.Contains(msg, "bad Content-Length"):
		return "InvalidHttpResponse"
	}
	return "ReadFailed"
}
