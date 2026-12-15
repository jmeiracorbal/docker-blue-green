package openbao

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"syscall"
	"time"
)

// Provisioning is complete only after the actual project socket is private
// and the proxy has authenticated with the expected read-only AppRole.
func waitProxyReady(ctx context.Context, project string, uid, gid int) error {
	socket, err := ProxySocketPath(project)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var last error
	for {
		last = probeProxy(ctx, socket, project, uid, gid)
		if last == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("OpenBao proxy did not authenticate for project %s: %w", project, last)
		case <-time.After(time.Second):
		}
	}
}

func probeProxy(ctx context.Context, socket, project string, uid, gid int) error {
	info, err := os.Lstat(socket)
	if err != nil {
		return fmt.Errorf("project socket unavailable: %w", err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || info.Mode() != os.ModeSocket|0600 || int(stat.Uid) != uid || int(stat.Gid) != gid {
		return errors.New("project socket has incorrect type, permissions or ownership")
	}
	client, err := newClientAtSocket(socket)
	if err != nil {
		return err
	}
	defer client.http.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://openbao-proxy/v1/auth/token/lookup-self", nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Vault-Request", "true")
	res, err := client.http.Do(req)
	if err != nil {
		return errors.New("project proxy authentication endpoint unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("project proxy authentication returned HTTP %d", res.StatusCode)
	}
	// The response may contain a token. Decode only policy names and never
	// include response bytes in an error or log.
	var response struct {
		Data struct {
			Policies []string `json:"policies"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&response); err != nil {
		return errors.New("invalid project proxy authentication response")
	}
	if len(response.Data.Policies) != 1 || response.Data.Policies[0] != "bluegreen-"+project+"-reader" {
		return errors.New("project proxy authenticated with an unexpected policy")
	}
	return nil
}
