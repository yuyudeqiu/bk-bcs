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

package api

import (
	"errors"
	"net/netip"
	"strings"
	"testing"

	zcommon "github.com/zenlayer/zenlayercloud-sdk-go/zenlayercloud/common"

	proto "github.com/Tencent/bk-bcs/bcs-services/bcs-cluster-manager/api/clustermanager"
	"github.com/Tencent/bk-bcs/bcs-services/bcs-cluster-manager/internal/cloudprovider"
)

func TestValidResourceID(t *testing.T) {
	cases := []struct {
		name string
		id   string
		want bool
	}{
		{name: "valid region", id: "ap-singapore-1", want: true},
		{name: "valid cluster id", id: "zks_cluster-01", want: true},
		{name: "empty", id: "", want: false},
		{name: "contains slash", id: "zks/cluster", want: false},
		{name: "contains space", id: "zks cluster", want: false},
		{name: "too long", id: strings.Repeat("a", 129), want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ValidResourceID(tc.id); got != tc.want {
				t.Fatalf("ValidResourceID(%q) = %v, want %v", tc.id, got, tc.want)
			}
		})
	}
}

func TestValidateAccountCredentials(t *testing.T) {
	cases := []struct {
		name    string
		account *proto.Account
		wantErr bool
	}{
		{name: "nil account", account: nil, wantErr: true},
		{name: "empty secretID", account: &proto.Account{SecretKey: "secret"}, wantErr: true},
		{name: "empty secretKey", account: &proto.Account{SecretID: "ak_123"}, wantErr: true},
		{name: "invalid secretID chars", account: &proto.Account{SecretID: "ak 123", SecretKey: "secret"}, wantErr: true},
		{name: "valid credentials", account: &proto.Account{SecretID: "ak_123-abc", SecretKey: "s3cr!t#key"}, wantErr: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateAccountCredentials(tc.account)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateAccountCredentials() err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestNewZKSClientValidation(t *testing.T) {
	if _, err := NewZKSClient(nil); !errors.Is(err, cloudprovider.ErrCloudCredentialLost) {
		t.Fatalf("expected ErrCloudCredentialLost for nil opt, got %v", err)
	}
	if _, err := NewZKSClient(&cloudprovider.CommonOption{}); !errors.Is(err, cloudprovider.ErrCloudCredentialLost) {
		t.Fatalf("expected ErrCloudCredentialLost for nil account, got %v", err)
	}
	cli, err := NewZKSClient(&cloudprovider.CommonOption{
		Account: &proto.Account{SecretID: "test-ak", SecretKey: "test-sk"},
		CommonConf: cloudprovider.CloudConf{
			CloudInternalEnable: true,
			CloudDomain:         "internal.zenlayer.local",
		},
	})
	if err != nil || cli == nil {
		t.Fatalf("expected valid client, got cli=%v err=%v", cli, err)
	}

	var nilCli *ZKSClient
	if err = nilCli.CheckServiceStatus(); !errors.Is(err, cloudprovider.ErrServerIsNil) {
		t.Fatalf("expected ErrServerIsNil for nil client, got %v", err)
	}
}

func TestFormatZKSErr(t *testing.T) {
	sdkErr := zcommon.NewZenlayerCloudSdkError("AUTHFAILURE_SIGNATURE_FAILURE", "bad signature", "req-1")
	got := formatZKSErr(sdkErr)
	if !strings.Contains(got, "AUTHFAILURE_SIGNATURE_FAILURE") || !strings.Contains(got, "req-1") {
		t.Fatalf("unexpected formatted sdk error: %q", got)
	}

	plainErr := errors.New("network timeout")
	if got = formatZKSErr(plainErr); got != "network timeout" {
		t.Fatalf("formatZKSErr(plain) = %q, want network timeout", got)
	}
}

func TestCollectPages(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	strPtr := func(v string) *string { return &v }

	t.Run("multi page success", func(t *testing.T) {
		got, err := collectPages(func(page, size int) ([]*string, *int, error) {
			if size != defaultPageSize {
				t.Fatalf("unexpected page size %d", size)
			}
			switch page {
			case 1:
				return []*string{strPtr("a"), strPtr("b")}, intPtr(3), nil
			case 2:
				return []*string{strPtr("c")}, intPtr(3), nil
			default:
				t.Fatalf("unexpected page %d", page)
				return nil, nil, nil
			}
		})
		if err != nil {
			t.Fatalf("collectPages returned err: %v", err)
		}
		if len(got) != 3 || *got[0] != "a" || *got[2] != "c" {
			t.Fatalf("unexpected items: %+v", got)
		}
	})

	t.Run("empty total", func(t *testing.T) {
		got, err := collectPages(func(_, _ int) ([]*string, *int, error) {
			return nil, intPtr(0), nil
		})
		if err != nil || len(got) != 0 {
			t.Fatalf("expected empty slice and nil err, got len=%d err=%v", len(got), err)
		}
	})

	t.Run("stalled empty batch", func(t *testing.T) {
		_, err := collectPages(func(_, _ int) ([]*string, *int, error) {
			return nil, intPtr(2), nil
		})
		if err == nil {
			t.Fatal("expected error on stalled empty batch")
		}
	})

	t.Run("overflow total", func(t *testing.T) {
		_, err := collectPages(func(_, _ int) ([]*string, *int, error) {
			return []*string{strPtr("a"), strPtr("b")}, intPtr(1), nil
		})
		if err == nil {
			t.Fatal("expected error when batch exceeds total")
		}
	})

	t.Run("fetch error propagates", func(t *testing.T) {
		wantErr := errors.New("upstream error")
		_, err := collectPages(func(_, _ int) ([]*string, *int, error) {
			return nil, nil, wantErr
		})
		if !errors.Is(err, wantErr) {
			t.Fatalf("expected %v, got %v", wantErr, err)
		}
	})
}

func TestParseAndValidateKubeConfig(t *testing.T) {
	//nolint:gosec // synthetic test fixture kubeconfig, not a real credential
	validTokenKubeConfig := `
apiVersion: v1
kind: Config
clusters:
- name: zks-cls-1
  cluster:
    server: https://127.0.0.1:6443
    certificate-authority-data: LS0tLS1CRUdJTiBDRVJUSUZJQ0FURS0tLS0tCg==
users:
- name: zks-admin
  user:
    token: test-bearer-token
contexts:
- name: default
  context:
    cluster: zks-cls-1
    user: zks-admin
current-context: default
`
	insecureKubeConfig := strings.Replace(
		validTokenKubeConfig,
		"certificate-authority-data: LS0tLS1CRUdJTiBDRVJUSUZJQ0FURS0tLS0tCg==",
		"insecure-skip-tls-verify: true",
		1,
	)
	httpKubeConfig := strings.Replace(validTokenKubeConfig, "https://", "http://", 1)
	execKubeConfig := `
apiVersion: v1
kind: Config
clusters:
- name: zks-cls-1
  cluster:
    server: https://127.0.0.1:6443
users:
- name: zks-admin
  user:
    exec:
      apiVersion: client.authentication.k8s.io/v1beta1
      command: /bin/sh
contexts:
- name: default
  context:
    cluster: zks-cls-1
    user: zks-admin
current-context: default
`

	cases := []struct {
		name    string
		raw     string
		wantErr bool
	}{
		{name: "valid https token kubeconfig", raw: validTokenKubeConfig, wantErr: false},
		{name: "reject insecure skip tls", raw: insecureKubeConfig, wantErr: true},
		{name: "reject plain http", raw: httpKubeConfig, wantErr: true},
		{name: "reject exec credential plugin", raw: execKubeConfig, wantErr: true},
		{name: "reject empty", raw: "", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, parsed, err := ParseAndValidateKubeConfig(tc.raw)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ParseAndValidateKubeConfig() err = %v, wantErr %v", err, tc.wantErr)
			}
			if !tc.wantErr && (cfg == nil || parsed == nil || len(parsed.Clusters) != 1) {
				t.Fatalf("expected valid rest and parsed config, got cfg=%v parsed=%v", cfg, parsed)
			}
		})
	}
}

func ipv4CIDR(a, b, c, d byte, bits int) string {
	return netip.PrefixFrom(netip.AddrFrom4([4]byte{a, b, c, d}), bits).String()
}

func TestValidateClusterName(t *testing.T) {
	cases := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{name: "ascii valid", input: "prod-zks-01", wantErr: false},
		{name: "chinese valid", input: "生产集群-1", wantErr: false},
		{name: "empty", input: "", wantErr: true},
		{name: "leading hyphen", input: "-bad", wantErr: true},
		{name: "underscore invalid", input: "bad_name", wantErr: true},
		{name: "too long", input: strings.Repeat("a", 64), wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateClusterName(tc.input)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateClusterName(%q) err=%v, wantErr=%v", tc.input, err, tc.wantErr)
			}
		})
	}
}

func TestValidateServiceCIDR(t *testing.T) {
	cases := []struct {
		name    string
		cidr    string
		wantErr bool
	}{
		{name: "valid 10/16", cidr: ipv4CIDR(10, 96, 0, 0, 16), wantErr: false},
		{name: "valid 172.16/20", cidr: ipv4CIDR(172, 16, 0, 0, 20), wantErr: false},
		{name: "valid 192.168/24", cidr: ipv4CIDR(192, 168, 10, 0, 24), wantErr: false},
		{name: "valid 100.64/16", cidr: ipv4CIDR(100, 64, 0, 0, 16), wantErr: false},
		{name: "host bits set", cidr: ipv4CIDR(10, 96, 0, 1, 16), wantErr: true},
		{name: "mask too broad", cidr: ipv4CIDR(10, 0, 0, 0, 11), wantErr: true},
		{name: "mask too narrow", cidr: ipv4CIDR(10, 96, 0, 0, 29), wantErr: true},
		{name: "outside allowed ranges", cidr: ipv4CIDR(8, 8, 0, 0, 16), wantErr: true},
		{name: "ipv6 rejected", cidr: "fd00::/112", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateServiceCIDR(tc.cidr)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateServiceCIDR(%q) err=%v, wantErr=%v", tc.cidr, err, tc.wantErr)
			}
		})
	}
}

func TestValidateCreateClusterNetwork(t *testing.T) {
	if err := ValidateCreateClusterNetwork("", "", nil); err != nil {
		t.Fatalf("auto network should succeed, got %v", err)
	}
	if err := ValidateCreateClusterNetwork("", "sub-1", nil); err == nil {
		t.Fatal("expected error when subnetId set without vpcId")
	}
	if err := ValidateCreateClusterNetwork("vpc-1", "", []string{"pod-1"}); err == nil {
		t.Fatal("expected error when subnetId missing with vpcId")
	}
	if err := ValidateCreateClusterNetwork("vpc-1", "sub-1", nil); err == nil {
		t.Fatal("expected error when podSubnetIds missing with vpcId")
	}
	if err := ValidateCreateClusterNetwork("vpc-1", "sub-1", []string{"p1", "p1"}); err == nil {
		t.Fatal("expected error on duplicate podSubnetIds")
	}
	if err := ValidateCreateClusterNetwork("vpc-1", "sub-1", []string{"p1", "p2", "p3", "p4", "p5", "p6"}); err == nil {
		t.Fatal("expected error on >5 podSubnetIds")
	}
	if err := ValidateCreateClusterNetwork("vpc-1", "sub-1", []string{"sub-1", "pod-2"}); err != nil {
		t.Fatalf("existing VPC valid combination failed: %v", err)
	}
}

func TestBuildCreateClusterRequest(t *testing.T) {
	t.Run("auto network with dry run", func(t *testing.T) {
		cls := &proto.Cluster{
			ClusterName: "zks-demo",
			Region:      "ap-singapore-1",
			ClusterBasicSettings: &proto.ClusterBasicSetting{
				Version:      "1.36.8-zenlayer.1",
				ClusterLevel: "zks.cluster.usr.std",
				ClusterTags:  map[string]string{"env": "dev"},
			},
			ClusterAdvanceSettings: &proto.ClusterAdvanceSetting{
				IPVS: true,
				ClusterConnectSetting: &proto.ClusterConnectSetting{
					IsExtranet:    true,
					SecurityGroup: "sg-1",
				},
			},
			NetworkSettings: &proto.NetworkSetting{
				ServiceIPv4CIDR: ipv4CIDR(10, 96, 0, 0, 16),
			},
			ExtraInfo: map[string]string{
				ExtraInfoNatGatewayEnabledKey: "true",
			},
		}

		req, err := BuildCreateClusterRequest(cls, "token-1", true)
		if err != nil {
			t.Fatalf("BuildCreateClusterRequest err: %v", err)
		}
		if req.VpcId != nil || req.SubnetId != nil || len(req.PodSubnetIds) != 0 {
			t.Fatalf("expected auto network fields omitted, got vpc=%v sub=%v pods=%v",
				req.VpcId, req.SubnetId, req.PodSubnetIds)
		}
		if req.DryRun == nil || !*req.DryRun {
			t.Fatal("expected DryRun=true")
		}
		if req.ProxyMode == nil || *req.ProxyMode != "ipvs" {
			t.Fatalf("expected ProxyMode=ipvs, got %v", req.ProxyMode)
		}
		if req.NatGatewayEnabled == nil || !*req.NatGatewayEnabled {
			t.Fatal("expected NatGatewayEnabled=true")
		}
		if req.EndpointPublicAccess == nil || !*req.EndpointPublicAccess {
			t.Fatal("expected EndpointPublicAccess=true")
		}
		if req.SecurityGroupId == nil || *req.SecurityGroupId != "sg-1" {
			t.Fatalf("expected SecurityGroupId=sg-1, got %v", req.SecurityGroupId)
		}
		if req.Tags == nil || len(req.Tags.Tags) != 1 {
			t.Fatalf("expected 1 tag, got %+v", req.Tags)
		}
	})

	t.Run("existing vpc network", func(t *testing.T) {
		cls := &proto.Cluster{
			ClusterName: "zks-existing-vpc",
			Region:      "ap-singapore-1",
			VpcID:       "vpc-1",
			ClusterBasicSettings: &proto.ClusterBasicSetting{
				Version:      "1.36.8-zenlayer.1",
				ClusterLevel: "zks.pro.xl",
				SubnetID:     "sub-cls-1",
			},
			NetworkSettings: &proto.NetworkSetting{
				EniSubnetIDs: []string{"sub-pod-1", "sub-pod-2"},
			},
		}

		req, err := BuildCreateClusterRequest(cls, "token-2", false)
		if err != nil {
			t.Fatalf("BuildCreateClusterRequest err: %v", err)
		}
		if req.VpcId == nil || *req.VpcId != "vpc-1" ||
			req.SubnetId == nil || *req.SubnetId != "sub-cls-1" ||
			len(req.PodSubnetIds) != 2 {
			t.Fatalf("unexpected existing vpc fields: %+v", req)
		}
		if req.DryRun != nil {
			t.Fatal("expected DryRun omitted when false")
		}
		if req.ProxyMode != nil {
			t.Fatalf("expected ProxyMode omitted when IPVS=false, got %v", *req.ProxyMode)
		}
	})

	t.Run("labels preferred over clusterTags", func(t *testing.T) {
		cls := &proto.Cluster{
			ClusterName: "zks-labels",
			Region:      "ap-singapore-1",
			Labels:      map[string]string{"team": "bcs", "env": "prod"},
			ClusterBasicSettings: &proto.ClusterBasicSetting{
				Version:      "1.36.8-zenlayer.1",
				ClusterLevel: "zks.cluster.usr.std",
				ClusterTags:  map[string]string{"env": "legacy"},
			},
		}

		req, err := BuildCreateClusterRequest(cls, "", false)
		if err != nil {
			t.Fatalf("BuildCreateClusterRequest err: %v", err)
		}
		if req.Tags == nil || len(req.Tags.Tags) != 2 ||
			*req.Tags.Tags[0].Key != "env" || *req.Tags.Tags[0].Value != "prod" ||
			*req.Tags.Tags[1].Key != "team" || *req.Tags.Tags[1].Value != "bcs" {
			t.Fatalf("expected top-level labels sorted, got %+v", req.Tags)
		}
	})

	t.Run("invalid natGatewayEnabled", func(t *testing.T) {
		cls := &proto.Cluster{
			ClusterName: "zks-bad-nat",
			Region:      "ap-singapore-1",
			ClusterBasicSettings: &proto.ClusterBasicSetting{
				Version:      "1.36.4-zenlayer.1",
				ClusterLevel: "STANDARD",
			},
			ExtraInfo: map[string]string{ExtraInfoNatGatewayEnabledKey: "yes"},
		}
		if _, err := BuildCreateClusterRequest(cls, "", false); err == nil {
			t.Fatal("expected error for invalid natGatewayEnabled")
		}
	})
}

func TestIsNotFoundSDKError(t *testing.T) {
	if !isNotFoundSDKError(zcommon.NewZenlayerCloudSdkError("RESOURCE_NOT_FOUND", "missing", "req-1")) {
		t.Fatal("expected RESOURCE_NOT_FOUND to match")
	}
	if !isNotFoundSDKError(zcommon.NewZenlayerCloudSdkError("InvalidCluster.NotFound", "missing", "req-2")) {
		t.Fatal("expected InvalidCluster.NotFound to match")
	}
	if isNotFoundSDKError(zcommon.NewZenlayerCloudSdkError("AUTHFAILURE_UNAUTHORIZED_OPERATION", "denied", "req-3")) {
		t.Fatal("unexpected match for auth error")
	}
}

func TestValidateNodePoolRules(t *testing.T) {
	// Name
	for _, valid := range []string{"a", "pool-01", "zks-worker-a1"} {
		if err := ValidateNodePoolName(valid); err != nil {
			t.Fatalf("expected valid name %q, got %v", valid, err)
		}
	}
	for _, bad := range []string{"", "-pool", "pool-", "Pool1", "pool_1", strings.Repeat("a", 57)} {
		if err := ValidateNodePoolName(bad); err == nil {
			t.Fatalf("expected invalid name %q", bad)
		}
	}

	// Password (8~16 chars, letter + digit + allowed special char, no secret echo in err)
	for _, valid := range []string{"Abc1234!", "Zks2026`pass", "Pass_99@ok"} {
		if err := ValidateNodePoolPassword(valid); err != nil {
			t.Fatalf("expected valid password, got %v", err)
		}
	}
	for _, bad := range []string{"Short1!", "nodigit!!", "12345678!", "NoSpecial1", "BadChar1#", strings.Repeat("a", 15) + "1!"} {
		err := ValidateNodePoolPassword(bad)
		if err == nil {
			t.Fatalf("expected invalid password %q", bad)
		}
		if strings.Contains(err.Error(), bad) {
			t.Fatalf("password leaked in error message: %s", err.Error())
		}
	}

	// Disks
	sysOK := &proto.DataDisk{DiskType: DiskCategoryStandardNVMeSSD, DiskSize: "50"}
	dataOK := []*proto.CloudDataDisk{
		{DiskType: DiskCategoryBasicNVMeSSD, DiskSize: "100", AutoFormatAndMount: true, MountTarget: "/data1"},
		{DiskType: DiskCategoryBasicNVMeSSD, DiskSize: "200", AutoFormatAndMount: true, MountTarget: "/data2"},
		{DiskType: DiskCategoryStandardNVMeSSD, DiskSize: "100", AutoFormatAndMount: false},
		{DiskType: DiskCategoryStandardNVMeSSD, DiskSize: "100", AutoFormatAndMount: false},
	}
	if err := ValidateNodePoolDisks(sysOK, dataOK, 40); err != nil {
		t.Fatalf("expected valid disks, got %v", err)
	}
	if err := ValidateNodePoolDisks(&proto.DataDisk{DiskSize: "20"}, nil, 40); err == nil {
		t.Fatal("expected error when systemDisk < minSystemDiskSize")
	}
	dupFormattedSize := []*proto.CloudDataDisk{
		{DiskSize: "100", AutoFormatAndMount: true, MountTarget: "/data1"},
		{DiskSize: "100", AutoFormatAndMount: true, MountTarget: "/data2"},
	}
	if err := ValidateNodePoolDisks(sysOK, dupFormattedSize, 40); err == nil {
		t.Fatal("expected error for duplicate formatted disk sizes")
	}
	rawWithMount := []*proto.CloudDataDisk{
		{DiskSize: "100", AutoFormatAndMount: false, MountTarget: "/data1"},
	}
	if err := ValidateNodePoolDisks(sysOK, rawWithMount, 40); err == nil {
		t.Fatal("expected error for raw disk with mountTarget")
	}

	// Labels / Taints / Tags / InitScript
	if err := ValidateNodePoolLabels(map[string]string{"app.example.com/role": "worker"}); err != nil {
		t.Fatalf("expected valid label, got %v", err)
	}
	if err := ValidateNodePoolLabels(map[string]string{"node.kubernetes.io/role": "worker"}); err == nil {
		t.Fatal("expected reserved label domain rejection")
	}
	if err := ValidateNodePoolTaints([]*proto.Taint{
		{Key: "gpu", Value: "true", Effect: "NoSchedule"},
		{Key: "gpu", Value: "true", Effect: "NoExecute"},
	}); err != nil {
		t.Fatalf("expected valid taints, got %v", err)
	}
	if err := ValidateNodePoolTaints([]*proto.Taint{
		{Key: "gpu", Value: "a", Effect: "NoSchedule"},
		{Key: "gpu", Value: "b", Effect: "NoSchedule"},
	}); err == nil {
		t.Fatal("expected duplicate (key, effect) taint rejection")
	}
	if err := ValidateNodePoolTags(map[string]string{"zks:owner": "a"}); err == nil {
		t.Fatal("expected reserved zks: tag prefix rejection")
	}
	if err := ValidateNodePoolInitScriptRaw(strings.Repeat("x", MaxInitScriptBytes+1)); err == nil {
		t.Fatal("expected oversized initScript rejection")
	}
	if err := ValidateNodePoolPublicNetwork(&proto.InternetAccessible{
		PublicIPAssigned:   true,
		InternetChargeType: PublicNetworkChargeByBandwidth,
	}); err == nil {
		t.Fatal("expected ByBandwidth without bandwidth > 0 to fail")
	}
	if err := ValidateNodePoolPublicNetwork(&proto.InternetAccessible{
		PublicIPAssigned:   true,
		InternetChargeType: "ByTraffic",
	}); err == nil {
		t.Fatal("expected unsupported internetChargeType ByTraffic to fail")
	}
	if err := ValidateNodePoolPublicNetwork(&proto.InternetAccessible{
		PublicIPAssigned:   true,
		InternetChargeType: PublicNetworkChargeByTrafficPackage,
	}); err != nil {
		t.Fatalf("expected ByTrafficPackage to pass, got %v", err)
	}
}

func TestBuildNodePoolRequests(t *testing.T) {
	group := &proto.NodeGroup{
		Name:             "worker-pool-1",
		CloudNodeGroupID: "np-123",
		NodeOS:           "img-ubuntu-1",
		Tags:             map[string]string{"env": "prod"},
		AutoScaling: &proto.AutoScalingGroup{
			Zones:       []string{"ap-sg-1a"},
			SubnetIDs:   []string{"subnet-1"},
			MinSize:     0,
			MaxSize:     20,
			DesiredSize: 2,
		},
		LaunchTemplate: &proto.LaunchConfiguration{
			InstanceType:     "z2a.cpu.4",
			SecurityGroupIDs: []string{"sg-1"},
			SystemDisk:       &proto.DataDisk{DiskType: DiskCategoryStandardNVMeSSD, DiskSize: "50"},
			KeyPair:          &proto.KeyInfo{KeyID: "key-123"},
			InternetAccess: &proto.InternetAccessible{
				PublicIPAssigned:     true,
				InternetChargeType:   PublicNetworkChargeByBandwidth,
				InternetMaxBandwidth: "10",
			},
		},
		NodeTemplate: &proto.NodeTemplate{
			Runtime: &proto.RunTimeInfo{ContainerRuntime: "containerd", RuntimeVersion: "1.7.20"},
			Labels:  map[string]string{"role": "app"},
			Taints:  []*proto.Taint{{Key: "dedicated", Value: "gpu", Effect: "NoSchedule"}},
			DataDisks: []*proto.CloudDataDisk{
				{DiskType: DiskCategoryBasicNVMeSSD, DiskSize: "100", AutoFormatAndMount: true, MountTarget: "/data"},
			},
		},
	}

	createReq, err := BuildCreateNodePoolRequest("zks-cls-1", group, "", "IyEvYmluL3No\n", "tok-1")
	if err != nil {
		t.Fatalf("BuildCreateNodePoolRequest err: %v", err)
	}
	if *createReq.ClusterId != "zks-cls-1" || *createReq.NodePoolName != "worker-pool-1" ||
		*createReq.KeyPairId != "key-123" || createReq.Password != nil || *createReq.DesiredSize != 2 ||
		*createReq.SystemDisk.DiskSize != 50 || len(createReq.DataDisks) != 1 ||
		*createReq.DataDisks[0].MountPoint != "/data" || *createReq.KubernetesConfig.InitScript != "IyEvYmluL3No" ||
		createReq.PublicNetwork == nil || !*createReq.PublicNetwork.Enabled || *createReq.PublicNetwork.BandwidthMbps != 10 {
		t.Fatalf("unexpected CreateNodePoolRequest: %+v", createReq)
	}

	// Mutually exclusive login rejected
	if _, err = BuildCreateNodePoolRequest("zks-cls-1", group, "Pass1234!", "", ""); err == nil {
		t.Fatal("expected error when both keyPair and password provided")
	}

	// ModifyNodePoolAttribute
	modReq, err := BuildModifyNodePoolAttributeRequest(group)
	if err != nil {
		t.Fatalf("BuildModifyNodePoolAttributeRequest err: %v", err)
	}
	if *modReq.NodePoolId != "np-123" || *modReq.NodePoolName != "worker-pool-1" ||
		*modReq.SubnetId != "subnet-1" || *modReq.SecurityGroupId != "sg-1" ||
		*modReq.RuntimeVersion != "1.7.20" || len(modReq.Labels) != 1 || len(modReq.Taints) != 1 {
		t.Fatalf("unexpected ModifyNodePoolAttributeRequest: %+v", modReq)
	}
}
