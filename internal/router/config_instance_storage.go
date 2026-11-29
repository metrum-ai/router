// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"path/filepath"
	"strings"
)

// resolveInstanceStoragePaths applies to a serving copy, after defaults are set.
// The canonical document keeps relative filenames for replicas with different bases.
func (c *Config) resolveInstanceStoragePaths() {
	base := c.InstanceBaseDir()
	if base == "" {
		return
	}
	resolve := func(path *string) {
		if *path != "" && !filepath.IsAbs(*path) {
			*path = filepath.Join(base, *path)
		}
	}
	resolve(&c.Admin.UnixSocket.Path)
	resolve(&c.Server.TLS.ClientCAFile)
	resolve(&c.Admin.TLS.ClientCAFile)
	for _, tls := range []*ListenerTLSConfig{&c.Server.TLS.ListenerTLSConfig, &c.Admin.TLS.ListenerTLSConfig} {
		credentials := &tls.ACME.DNS.Credentials
		for _, path := range []*string{&tls.CertFile, &tls.KeyFile, &tls.ACME.EAB.HMACKeyFile,
			&credentials.APITokenFile, &credentials.APIKeyFile, &credentials.EmailFile,
			&credentials.TokenFile, &credentials.AccessKeyIDFile, &credentials.SecretAccessKeyFile,
			&credentials.SessionTokenFile} {
			resolve(path)
		}
	}
	mtls := &c.Admin.Authentication.MTLS
	for i := range mtls.CAFiles {
		resolve(&mtls.CAFiles[i])
	}
	for i := range mtls.TrustDomains {
		for j := range mtls.TrustDomains[i].CAFiles {
			resolve(&mtls.TrustDomains[i].CAFiles[j])
		}
	}
	if c.declaredStatePath == "" {
		c.declaredStatePath = c.StatePath
	}
	resolve(&c.StatePath)
	resolve(&c.Server.Logging.Path)
	resolve(&c.Server.Security.Events.Path)
	resolve(&c.Server.AdminAuth.Authorization.PolicyFile)
	if driver := c.Server.UsageDB.Driver; driver == "" || strings.EqualFold(driver, "sqlite") {
		resolve(&c.Server.UsageDB.Path)
	}
	if driver := c.Server.ConfigSource.Driver; driver == "" || strings.EqualFold(driver, "sqlite") {
		resolve(&c.Server.ConfigSource.Path)
	}
}
