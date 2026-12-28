/*
 * Tencent is pleased to support the open source community by making Blueking Container Service available.
 * Copyright (C) 2019 THL A29 Limited, a Tencent company. All rights reserved.
 * Licensed under the MIT License (the "License"); you may not use this file except
 * in compliance with the License. You may obtain a copy of the License at
 * http://opensource.org/licenses/MIT
 * Unless required by applicable law or agreed to in writing, software distributed under
 * the License is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND,
 * either express or implied. See the License for the specific language governing permissions and
 * limitations under the License.
 */

package mongo

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// BuildTLSConfig builds a *tls.Config from mongo Options.
// It returns (nil, nil) when TLS is disabled and no TLS fields are set so callers
// keep plain TCP behavior by default.
func BuildTLSConfig(opt *Options) (*tls.Config, error) {
	if opt == nil {
		return nil, nil
	}

	caFile := strings.TrimSpace(opt.TLSCAFile)
	certFile := strings.TrimSpace(opt.TLSCertFile)
	keyFile := strings.TrimSpace(opt.TLSKeyFile)
	hasTLSField := caFile != "" || certFile != "" || keyFile != "" ||
		opt.TLSKeyPassword != "" || opt.TLSInsecureSkipVerify

	if !opt.TLSEnabled {
		if hasTLSField {
			return nil, fmt.Errorf("mongo TLS is disabled but TLS options are set; enable TLSEnabled to use TLS")
		}
		return nil, nil
	}

	tlsCfg := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: opt.TLSInsecureSkipVerify, // nolint:gosec // controlled explicitly by caller config, default false
	}

	if caFile != "" {
		caPool, err := loadMongoCA(caFile)
		if err != nil {
			return nil, fmt.Errorf("load mongo TLS CA file %s failed: %w", caFile, err)
		}
		tlsCfg.RootCAs = caPool
	}

	if (certFile == "") != (keyFile == "") {
		return nil, fmt.Errorf("both TLSCertFile and TLSKeyFile must be specified for mongo mTLS")
	}
	if certFile == "" && opt.TLSKeyPassword != "" {
		return nil, fmt.Errorf("TLSKeyPassword requires both TLSCertFile and TLSKeyFile")
	}
	if certFile != "" {
		cert, err := loadMongoClientCert(certFile, keyFile, opt.TLSKeyPassword)
		if err != nil {
			return nil, fmt.Errorf("load mongo TLS client certificate failed: %w", err)
		}
		tlsCfg.Certificates = []tls.Certificate{cert}
	}

	return tlsCfg, nil
}

func loadMongoCA(caFile string) (*x509.CertPool, error) {
	cleanPath := filepath.Clean(caFile)
	caPEM, err := os.ReadFile(cleanPath)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("no valid CA certificates found in PEM file")
	}
	return pool, nil
}

func loadMongoClientCert(certFile, keyFile, password string) (tls.Certificate, error) {
	certPEM, err := os.ReadFile(filepath.Clean(certFile))
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("read cert file %s: %w", certFile, err)
	}
	keyPEM, err := os.ReadFile(filepath.Clean(keyFile))
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("read key file %s: %w", keyFile, err)
	}
	if password != "" {
		block, _ := pem.Decode(keyPEM)
		if block == nil {
			return tls.Certificate{}, fmt.Errorf("decode private key PEM failed")
		}
		if !x509.IsEncryptedPEMBlock(block) { // nolint:staticcheck // support legacy encrypted PEM keys
			return tls.Certificate{}, fmt.Errorf("private key is not encrypted but TLSKeyPassword is set")
		}
		decrypted, decErr := x509.DecryptPEMBlock(block, []byte(password)) // nolint:staticcheck // support legacy encrypted PEM keys
		if decErr != nil {
			return tls.Certificate{}, fmt.Errorf("decrypt private key failed: %w", decErr)
		}
		keyPEM = pem.EncodeToMemory(&pem.Block{
			Type:  block.Type,
			Bytes: decrypted,
		})
	}
	return tls.X509KeyPair(certPEM, keyPEM)
}
