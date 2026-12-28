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
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func generateTestCertFiles(t *testing.T, dir string, keyPassword string) (caFile, certFile, keyFile string) {
	t.Helper()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate ca key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create ca cert: %v", err)
	}
	caFile = filepath.Join(dir, "ca.pem")
	if err = os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600); err != nil {
		t.Fatalf("write ca.pem: %v", err)
	}

	clientKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate client key: %v", err)
	}
	clientTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "test-client"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	clientDER, err := x509.CreateCertificate(rand.Reader, clientTmpl, caTmpl, &clientKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create client cert: %v", err)
	}
	certFile = filepath.Join(dir, "client.pem")
	if err = os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: clientDER}), 0o600); err != nil {
		t.Fatalf("write client.pem: %v", err)
	}

	keyDER, err := x509.MarshalECPrivateKey(clientKey)
	if err != nil {
		t.Fatalf("marshal client key: %v", err)
	}
	keyBlock := &pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}
	if keyPassword != "" {
		keyBlock, err = x509.EncryptPEMBlock(rand.Reader, keyBlock.Type, keyBlock.Bytes, []byte(keyPassword), x509.PEMCipherAES256) // nolint:staticcheck
		if err != nil {
			t.Fatalf("encrypt client key: %v", err)
		}
	}
	keyFile = filepath.Join(dir, "client.key")
	if err = os.WriteFile(keyFile, pem.EncodeToMemory(keyBlock), 0o600); err != nil {
		t.Fatalf("write client.key: %v", err)
	}
	return caFile, certFile, keyFile
}

func TestBuildTLSConfig(t *testing.T) {
	dir := t.TempDir()
	caFile, certFile, keyFile := generateTestCertFiles(t, dir, "")
	_, encCertFile, encKeyFile := generateTestCertFiles(t, t.TempDir(), "s3cr3t")
	badPEM := filepath.Join(dir, "bad.pem")
	if err := os.WriteFile(badPEM, []byte("not a pem"), 0o600); err != nil {
		t.Fatalf("write bad.pem: %v", err)
	}

	tests := []struct {
		name      string
		opt       *Options
		wantNil   bool
		wantErr   bool
		checkFunc func(t *testing.T, cfg *tls.Config)
	}{
		{
			name:    "nil options returns nil",
			opt:     nil,
			wantNil: true,
		},
		{
			name:    "tls disabled and empty fields returns nil",
			opt:     &Options{},
			wantNil: true,
		},
		{
			name:    "tls disabled with ca file fails",
			opt:     &Options{TLSCAFile: caFile},
			wantErr: true,
		},
		{
			name:    "tls disabled with insecure skip fails",
			opt:     &Options{TLSInsecureSkipVerify: true},
			wantErr: true,
		},
		{
			name: "tls enabled with system ca defaults to strict verify",
			opt:  &Options{TLSEnabled: true},
			checkFunc: func(t *testing.T, cfg *tls.Config) {
				if cfg.MinVersion != tls.VersionTLS12 {
					t.Fatalf("expected TLS 1.2 min version, got %#x", cfg.MinVersion)
				}
				if cfg.InsecureSkipVerify {
					t.Fatalf("expected InsecureSkipVerify=false by default")
				}
				if cfg.RootCAs != nil {
					t.Fatalf("expected nil RootCAs for system pool")
				}
			},
		},
		{
			name: "tls enabled with ca file verifies strictly",
			opt: &Options{
				TLSEnabled: true,
				TLSCAFile:  caFile,
			},
			checkFunc: func(t *testing.T, cfg *tls.Config) {
				if cfg.RootCAs == nil {
					t.Fatalf("expected RootCAs to be loaded")
				}
				if cfg.InsecureSkipVerify {
					t.Fatalf("expected InsecureSkipVerify=false when not configured")
				}
			},
		},
		{
			name: "tls enabled with ca and client cert (mTLS) keeps strict verify",
			opt: &Options{
				TLSEnabled:  true,
				TLSCAFile:   caFile,
				TLSCertFile: certFile,
				TLSKeyFile:  keyFile,
			},
			checkFunc: func(t *testing.T, cfg *tls.Config) {
				if cfg.RootCAs == nil {
					t.Fatalf("expected RootCAs to be loaded")
				}
				if len(cfg.Certificates) != 1 {
					t.Fatalf("expected 1 client certificate, got %d", len(cfg.Certificates))
				}
				if cfg.InsecureSkipVerify {
					t.Fatalf("expected InsecureSkipVerify=false for mTLS")
				}
			},
		},
		{
			name: "tls enabled with encrypted client key",
			opt: &Options{
				TLSEnabled:     true,
				TLSCAFile:      caFile,
				TLSCertFile:    encCertFile,
				TLSKeyFile:     encKeyFile,
				TLSKeyPassword: "s3cr3t",
			},
			checkFunc: func(t *testing.T, cfg *tls.Config) {
				if len(cfg.Certificates) != 1 {
					t.Fatalf("expected 1 decrypted client certificate, got %d", len(cfg.Certificates))
				}
			},
		},
		{
			name: "tls enabled with explicit insecure skip verify",
			opt: &Options{
				TLSEnabled:            true,
				TLSInsecureSkipVerify: true,
			},
			checkFunc: func(t *testing.T, cfg *tls.Config) {
				if !cfg.InsecureSkipVerify {
					t.Fatalf("expected InsecureSkipVerify=true when explicitly enabled")
				}
			},
		},
		{
			name:    "only cert file without key file fails",
			opt:     &Options{TLSEnabled: true, TLSCertFile: certFile},
			wantErr: true,
		},
		{
			name:    "only key file without cert file fails",
			opt:     &Options{TLSEnabled: true, TLSKeyFile: keyFile},
			wantErr: true,
		},
		{
			name:    "key password without cert and key fails",
			opt:     &Options{TLSEnabled: true, TLSKeyPassword: "pw"},
			wantErr: true,
		},
		{
			name:    "key password with unencrypted key fails",
			opt:     &Options{TLSEnabled: true, TLSCertFile: certFile, TLSKeyFile: keyFile, TLSKeyPassword: "pw"},
			wantErr: true,
		},
		{
			name:    "wrong key password fails",
			opt:     &Options{TLSEnabled: true, TLSCertFile: encCertFile, TLSKeyFile: encKeyFile, TLSKeyPassword: "wrong"},
			wantErr: true,
		},
		{
			name:    "invalid ca pem fails",
			opt:     &Options{TLSEnabled: true, TLSCAFile: badPEM},
			wantErr: true,
		},
		{
			name:    "missing ca file fails",
			opt:     &Options{TLSEnabled: true, TLSCAFile: filepath.Join(dir, "missing.pem")},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := BuildTLSConfig(tc.opt)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantNil {
				if cfg != nil {
					t.Fatalf("expected nil tls.Config, got %+v", cfg)
				}
				return
			}
			if cfg == nil {
				t.Fatalf("expected non-nil tls.Config")
			}
			if tc.checkFunc != nil {
				tc.checkFunc(t, cfg)
			}
		})
	}
}
