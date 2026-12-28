package peer

import (
	"net/http"
	"time"

	"airpane/internal/lan"
)

func (i *Identity) Transport(expected string) *http.Transport {
	return &http.Transport{
		DialContext:     lan.DialContext,
		TLSClientConfig: i.ClientTLS(expected), TLSHandshakeTimeout: 6 * time.Second,
		IdleConnTimeout: 30 * time.Second, MaxIdleConnsPerHost: 4,
	}
}
