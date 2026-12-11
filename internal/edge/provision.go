package edge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// PrepareProject creates the initial non-secret project environment from the
// existing shared Edge contract, or establishes that contract for the first
// project. Explicit overrides may not change existing settings.
func (m Manager) PrepareProject(ctx context.Context, path string, requested map[string]string) error {
	if m.Runner == nil {
		return errors.New("Edge runner is required")
	}
	values, existing, err := loadProvisioningSettings(path)
	if err != nil {
		return err
	}
	shared, _, err := loadProvisioningSettings(filepath.Join(m.Root, ".env"))
	if err != nil {
		return err
	}
	if !existing {
		values = shared
	}
	values,err=provisioningSettings(values,requested)
	if err!=nil{return err}
	if err := m.ensure(ctx, values); err != nil {
		return err
	}
	if existing {
		return nil
	}
	// Do not overwrite another process's file or any existing application
	// variables. A completed Edge setup can be reused after interruption.
	f, err := os.CreateTemp(filepath.Dir(path), ".project-env-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := f.Write(encodeEnv(values)); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Link(f.Name(), path); err != nil {
		return fmt.Errorf("create project environment without replacing existing file: %w", err)
	}
	return syncDirectory(filepath.Dir(path))
}

func loadProvisioningSettings(path string) (map[string]string, bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, false, fmt.Errorf("expected a private regular environment file: %s", path)
	}
	values := map[string]string{}
	for _, key := range settingNames {
		values[key] = ""
	}
	if err := readSettings(path, values); err != nil {
		return nil, false, err
	}
	if err := validateSettings(values); err != nil {
		return nil, false, err
	}
	return values, true, nil
}

func (m Manager) PrepareHost(ctx context.Context,requested map[string]string)error{
    values,_,err:=loadProvisioningSettings(filepath.Join(m.Root,".env"))
    if err!=nil{return err}
    values,err=provisioningSettings(values,requested)
    if err!=nil{return err}
    return m.ensure(ctx,values)
}
func provisioningSettings(values,requested map[string]string)(map[string]string,error){
	// A new host has no established settings. Defaults are the explicit
	// initial configuration; there is no implicit adoption of other proxies.
	if values == nil {
		values = map[string]string{
			"DEPLOY_NETWORK": "bluegreen",
			"CADDY_IMAGE": "caddy:2.10.2-alpine",
			"CADDY_ACME_EMAIL": "",
			"HTTP_PORT": "80",
			"HTTPS_PORT": "443",
		}
		for key, value := range requested {
			if _, ok := values[key]; !ok {
				return nil, fmt.Errorf("unknown Edge setting %s", key)
			}
			values[key] = value
		}
	} else {
		for key, value := range requested {
			if current, ok := values[key]; !ok || current != value {
				return nil, fmt.Errorf("requested %s conflicts with existing Edge settings", key)
			}
		}
	}
	if err := validateSettings(values); err != nil {
		return nil, err
	}
    return values,nil
}
