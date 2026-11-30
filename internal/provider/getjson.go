// SPDX-License-Identifier: GPL-3.0-or-later

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// ErrNotFound is a provider's "no such user or list".
var ErrNotFound = fmt.Errorf("not found at the provider")

// GetJSON fetches an address into out, with the headers given; 404 is ErrNotFound, 401 and 403
// are ErrSignIn. For the providers without OAuth.
func GetJSON(ctx context.Context, client *http.Client, address string, headers map[string]string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
		return json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(out)
	case http.StatusNotFound:
		return ErrNotFound
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrSignIn
	default:
		return fmt.Errorf("%s: HTTP %d", strings.SplitN(address, "?", 2)[0], resp.StatusCode)
	}
}
