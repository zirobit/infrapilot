package delivery

import "net/http"

// NewReceiverTestClient uses the test receiver's TLS roots and transport. Only linked into the test binary.
func NewReceiverTestClient(client *http.Client, dir string) *Providers {
	return &Providers{client: client, secrets: dir}
}
