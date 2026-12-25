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

package zenlayer

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Tencent/bk-bcs/bcs-common/common/modules"
	zec "github.com/zenlayer/zenlayercloud-sdk-go/zenlayercloud/zec20250901"
	zks "github.com/zenlayer/zenlayercloud-sdk-go/zenlayercloud/zks20261201"

	proto "github.com/Tencent/bk-bcs/bcs-services/bcs-cluster-manager/api/clustermanager"
	"github.com/Tencent/bk-bcs/bcs-services/bcs-cluster-manager/internal/cloudprovider"
	"github.com/Tencent/bk-bcs/bcs-services/bcs-cluster-manager/internal/cloudprovider/zenlayer/api"
	"github.com/Tencent/bk-bcs/bcs-services/bcs-cluster-manager/internal/common"
	"github.com/Tencent/bk-bcs/bcs-services/bcs-cluster-manager/internal/options"
	"github.com/Tencent/bk-bcs/bcs-services/bcs-cluster-manager/internal/store"
)

func strPtr(v string) *string { return &v }

func TestCloudAccountValidateGuards(t *testing.T) {
	v := &CloudValidateManager{}

	if err := v.CreateCloudAccountValidate(nil); err == nil {
		t.Fatal("expected error for nil account in CreateCloudAccountValidate")
	}
	if err := v.CreateCloudAccountValidate(&proto.Account{}); err == nil {
		t.Fatal("expected error for empty credentials in CreateCloudAccountValidate")
	}
	if err := v.ImportCloudAccountValidate(nil); err == nil {
		t.Fatal("expected error for nil account in ImportCloudAccountValidate")
	}

	options.SetGlobalCMOptions(&options.ClusterManagerOptions{})
	if err := v.ImportCloudAccountValidate(&proto.Account{
		SecretID:  "ak-1",
		SecretKey: "sk-1",
	}); err == nil {
		t.Fatal("expected error when credential encryption is disabled")
	}
}

func TestSyncClusterMetaFromZKS(t *testing.T) {
	api.SyncClusterMetaFromZKS(nil, &zks.ClusterInfo{}, nil)
	api.SyncClusterMetaFromZKS(&proto.Cluster{}, nil, nil)

	module := &proto.ClusterModule{WorkerModuleID: "101", WorkerModuleName: "worker"}
	nodeSettings := &proto.NodeSetting{DockerGraphPath: "/data/docker"}
	cls := &proto.Cluster{
		ClusterID: "BCS-K8S-10001",
		Region:    "ap-singapore-1",
		ClusterBasicSettings: &proto.ClusterBasicSetting{
			OS:          "ubuntu22.04",
			ClusterTags: map[string]string{"env": "prod"},
			Module:      module,
		},
		NetworkSettings: &proto.NetworkSetting{MaxNodePodNum: 64},
		NodeSettings:    nodeSettings,
		ExtraInfo:       map[string]string{"ImportType": "cloud", "apiServer": "https://example.invalid", "projectCode": "proj"},
	}
	enabled := true
	info := &zks.ClusterInfo{
		SubnetId: strPtr("subnet-1"),
		PodSubnets: []*zks.ClusterPodSubnet{
			nil, {}, {SubnetId: strPtr("")}, {SubnetId: strPtr("pod-b")},
			{SubnetId: strPtr("pod-a")}, {SubnetId: strPtr("pod-b")},
		},
		EndpointPublicAccess: &enabled,
		SecurityGroupId:      strPtr("sg-1"),
		NatGatewayEnabled:    &enabled,
		ClusterId:            strPtr("zks-cls-123"),
		RegionId:             strPtr("ap-singapore-1"),
		VpcId:                strPtr("vpc-abc"),
		CurrentVersion:       strPtr("1.30.2"),
		ClusterSpec:          strPtr("L20"),
		ServiceCidr:          strPtr("127.0.0.0/24"),
		SubnetCidr:           strPtr("127.0.1.0/24"),
		ContainerNetworkType: strPtr("VPC_NATIVE"),
		ProxyMode:            strPtr("ipvs"),
	}
	area := &proto.CloudArea{BkCloudID: 1}

	api.SyncClusterMetaFromZKS(cls, info, area)

	if cls.SystemID != "zks-cls-123" {
		t.Fatalf("SystemID = %q, want zks-cls-123", cls.SystemID)
	}
	if cls.ManageType != common.ClusterManageTypeManaged {
		t.Fatalf("ManageType = %q, want %q", cls.ManageType, common.ClusterManageTypeManaged)
	}
	if cls.VpcID != "vpc-abc" {
		t.Fatalf("VpcID = %q, want vpc-abc", cls.VpcID)
	}
	if cls.ClusterBasicSettings.Version != "1.30.2" || cls.ClusterBasicSettings.VersionName != "1.30.2" {
		t.Fatalf("unexpected basic settings version: %+v", cls.ClusterBasicSettings)
	}
	if cls.ClusterBasicSettings.ClusterLevel != "L20" || cls.ClusterBasicSettings.Area.BkCloudID != 1 ||
		cls.ClusterBasicSettings.Module != module || cls.ClusterBasicSettings.OS != "ubuntu22.04" ||
		cls.ClusterBasicSettings.ClusterTags["env"] != "prod" {
		t.Fatalf("unexpected basic settings: %+v", cls.ClusterBasicSettings)
	}
	if !cls.ClusterAdvanceSettings.IPVS || cls.ClusterAdvanceSettings.NetworkType != "VPC_NATIVE" {
		t.Fatalf("unexpected advance settings: %+v", cls.ClusterAdvanceSettings)
	}
	if cls.NetworkSettings.ServiceIPv4CIDR != "127.0.0.0/24" || cls.NetworkSettings.MaxServiceNum != 256 ||
		cls.NetworkSettings.MaxNodePodNum != 64 {
		t.Fatalf("unexpected network settings: %+v", cls.NetworkSettings)
	}
	if cls.NetworkSettings.ClusterIPv4CIDR != "127.0.1.0/24" || cls.NodeSettings != nodeSettings {
		t.Fatalf("unexpected ClusterIPv4CIDR %q or NodeSettings %+v", cls.NetworkSettings.ClusterIPv4CIDR, cls.NodeSettings)
	}
	if cls.NetworkType != common.ClusterUnderlayNetwork || cls.ClusterBasicSettings.SubnetID != "subnet-1" {
		t.Fatal("missing underlay network or cluster subnet")
	}
	if !slices.Equal(cls.NetworkSettings.EniSubnetIDs, []string{"pod-b", "pod-a"}) {
		t.Fatalf("unexpected pod subnets: %v", cls.NetworkSettings.EniSubnetIDs)
	}
	connect := cls.ClusterAdvanceSettings.ClusterConnectSetting
	if connect == nil || !connect.IsExtranet || connect.SecurityGroup != "sg-1" {
		t.Fatalf("unexpected connection settings: %+v", connect)
	}
	if cls.ExtraInfo["natGatewayEnabled"] != "true" || cls.ExtraInfo["ImportType"] != "cloud" ||
		cls.ExtraInfo["apiServer"] != "https://example.invalid" || cls.ExtraInfo["projectCode"] != "proj" {
		t.Fatal("unexpected extra info after import")
	}

	// Partial ZKS response must preserve previously persisted DB metadata.
	connect.Domain = "example.invalid"
	api.SyncClusterMetaFromZKS(cls, &zks.ClusterInfo{ClusterId: strPtr("zks-cls-123")}, nil)
	if cls.VpcID != "vpc-abc" || cls.ClusterBasicSettings.Version != "1.30.2" ||
		cls.ClusterBasicSettings.ClusterLevel != "L20" || cls.ClusterBasicSettings.Area != area ||
		cls.ClusterBasicSettings.Module != module || cls.ClusterBasicSettings.SubnetID != "subnet-1" ||
		!cls.ClusterAdvanceSettings.IPVS || cls.ClusterAdvanceSettings.NetworkType != "VPC_NATIVE" ||
		cls.NetworkSettings.ClusterIPv4CIDR != "127.0.1.0/24" ||
		cls.NetworkSettings.ServiceIPv4CIDR != "127.0.0.0/24" || cls.NetworkSettings.MaxServiceNum != 256 ||
		!slices.Equal(cls.NetworkSettings.EniSubnetIDs, []string{"pod-b", "pod-a"}) ||
		cls.ExtraInfo["natGatewayEnabled"] != "true" {
		t.Fatalf("partial refresh overwrote persisted metadata: %+v", cls)
	}
	if cls.ClusterAdvanceSettings.ClusterConnectSetting != connect || connect.Domain != "example.invalid" ||
		!connect.IsExtranet || connect.SecurityGroup != "sg-1" {
		t.Fatal("partial refresh lost existing connection settings")
	}

	// Explicit empty PodSubnets clears EniSubnetIDs, and InitVersion is used when CurrentVersion is empty.
	api.SyncClusterMetaFromZKS(cls, &zks.ClusterInfo{
		InitVersion: strPtr("1.31.0"),
		PodSubnets:  []*zks.ClusterPodSubnet{},
	}, nil)
	if cls.ClusterBasicSettings.Version != "1.31.0" || len(cls.NetworkSettings.EniSubnetIDs) != 0 {
		t.Fatalf("expected InitVersion fallback and cleared PodSubnets, got version=%q subnets=%v",
			cls.ClusterBasicSettings.Version, cls.NetworkSettings.EniSubnetIDs)
	}

	// Fresh cluster with unknown endpoint/securityGroup must not allocate an empty ClusterConnectSetting.
	fresh := &proto.Cluster{ClusterID: "BCS-K8S-10009"}
	api.SyncClusterMetaFromZKS(fresh, &zks.ClusterInfo{ClusterId: strPtr("zks-fresh")}, nil)
	if fresh.ClusterAdvanceSettings.ClusterConnectSetting != nil {
		t.Fatalf("expected nil ClusterConnectSetting when ZKS omits endpoint/sg, got %+v",
			fresh.ClusterAdvanceSettings.ClusterConnectSetting)
	}
}

func TestBuildImportClusterTask(t *testing.T) {
	options.SetGlobalCMOptions(&options.ClusterManagerOptions{})

	taskMgrInstance := newtask()
	works := taskMgrInstance.GetAllTask()
	if _, ok := works[registerClusterKubeConfigStep.StepMethod]; !ok {
		t.Fatalf("missing task handler %s", registerClusterKubeConfigStep.StepMethod)
	}
	if _, ok := works[importClusterNodesStep.StepMethod]; !ok {
		t.Fatalf("missing task handler %s", importClusterNodesStep.StepMethod)
	}

	cls := &proto.Cluster{
		ClusterID: "BCS-K8S-10002",
		ProjectID: "proj-1",
		Provider:  cloudName,
		SystemID:  "zks-cls-456",
	}
	opt := &cloudprovider.ImportClusterOption{
		Cloud:    &proto.Cloud{CloudID: cloudName, CloudProvider: cloudName},
		Operator: "tester",
	}

	task, err := taskMgrInstance.BuildImportClusterTask(cls, opt)
	if err != nil {
		t.Fatalf("BuildImportClusterTask returned err: %v", err)
	}

	wantSteps := []string{
		registerClusterKubeConfigStep.StepMethod,
		importClusterNodesStep.StepMethod,
		cloudprovider.WatchTask,
	}
	if len(task.StepSequence) != len(wantSteps) {
		t.Fatalf("StepSequence = %v, want %v", task.StepSequence, wantSteps)
	}
	for i, stepName := range wantSteps {
		if task.StepSequence[i] != stepName {
			t.Fatalf("StepSequence[%d] = %q, want %q", i, task.StepSequence[i], stepName)
		}
		if _, ok := task.Steps[stepName]; !ok {
			t.Fatalf("missing step definition for %q", stepName)
		}
	}
	if task.CurrentStep != wantSteps[0] {
		t.Fatalf("CurrentStep = %q, want %q", task.CurrentStep, wantSteps[0])
	}
	if task.CommonParams[cloudprovider.JobTypeKey.String()] != cloudprovider.ImportClusterJob.String() {
		t.Fatalf("unexpected JobType param: %q", task.CommonParams[cloudprovider.JobTypeKey.String()])
	}
	if task.CommonParams[cloudprovider.OperatorKey.String()] != "tester" {
		t.Fatalf("unexpected Operator param: %q", task.CommonParams[cloudprovider.OperatorKey.String()])
	}

	if _, err = taskMgrInstance.BuildImportClusterTask(nil, opt); err == nil {
		t.Fatal("expected error for nil cluster")
	}
	if _, err = taskMgrInstance.BuildImportClusterTask(cls, nil); err == nil {
		t.Fatal("expected error for nil option")
	}
}

func TestValidateParameterGuards(t *testing.T) {
	v := &CloudValidateManager{}
	validAcc := &proto.Account{SecretID: "ak-1", SecretKey: "sk-1"}
	validOpt := &cloudprovider.CommonOption{Account: validAcc, Region: "ap-sg-1"}

	if err := v.ImportClusterValidate(nil, validOpt); err == nil {
		t.Fatal("expected error for nil request")
	}
	if err := v.ImportClusterValidate(&proto.ImportClusterReq{}, nil); err == nil {
		t.Fatal("expected error for nil option")
	}
	if err := v.ImportClusterValidate(&proto.ImportClusterReq{
		AccountID: "acc-1",
		Region:    "ap-sg-1",
		CloudMode: &proto.ImportCloudMode{CloudID: "zks-1", KubeConfig: "raw"},
	}, validOpt); err == nil {
		t.Fatal("expected error when kubeconfig is supplied for ZKS import")
	}
	if err := v.ImportClusterValidate(&proto.ImportClusterReq{
		AccountID: "acc-1",
		Region:    "bad region",
		CloudMode: &proto.ImportCloudMode{CloudID: "zks-1"},
	}, validOpt); err == nil {
		t.Fatal("expected error for invalid region")
	}

	if err := v.ListCloudRegionClusterValidate(nil, validAcc); err == nil {
		t.Fatal("expected error for nil list request")
	}
	if err := v.ListCloudRegionClusterValidate(&proto.ListCloudRegionClusterRequest{
		AccountID: "acc-1",
		Region:    "ap-sg-1",
	}, validAcc); err != nil {
		t.Fatalf("expected valid list request, got %v", err)
	}
}

func TestClusterAndNodeManagerContracts(t *testing.T) {
	clsMgr := &Cluster{}
	if err := clsMgr.CheckHighAvailabilityMasterNodes(nil, nil, nil); err != nil {
		t.Fatalf("CheckHighAvailabilityMasterNodes should return nil, got %v", err)
	}
	if err := clsMgr.AppendCloudNodeInfo(context.Background(), nil, nil); err != nil {
		t.Fatalf("AppendCloudNodeInfo should return nil, got %v", err)
	}
	if !clsMgr.CheckIfGetNodesFromCluster(context.Background(), nil, nil) {
		t.Fatal("CheckIfGetNodesFromCluster should return true for managed ZKS clusters")
	}
	if _, err := clsMgr.ImportCluster(nil, nil); err == nil {
		t.Fatal("expected error for nil cluster in ImportCluster")
	}
	if _, err := clsMgr.DeleteCluster(nil, nil); err == nil {
		t.Fatal("expected error for nil cluster in DeleteCluster")
	}
	if _, err := clsMgr.ListCluster(nil); err == nil {
		t.Fatal("expected error for nil option in ListCluster")
	}
	if _, err := clsMgr.CheckClusterEndpointStatus("zks-1", true, nil); err == nil {
		t.Fatal("expected error for nil option in CheckClusterEndpointStatus")
	}

	nm := &NodeManager{}
	if _, err := nm.GetCloudRegions(nil); err == nil {
		t.Fatal("expected error for nil option in GetCloudRegions")
	}

	cim := &CloudInfoManager{}
	if err := cim.UpdateClusterCloudInfo(&proto.Cluster{}); err != nil {
		t.Fatalf("UpdateClusterCloudInfo should return nil, got %v", err)
	}
	if err := cim.UpdateClusterCloudInfo(nil); err == nil {
		t.Fatal("expected error for nil cluster in UpdateClusterCloudInfo")
	}

	vm := &VPCManager{}
	if _, err := vm.CheckConflictInVpcCidr("vpc-1", "10.96.0.0/16", nil); err == nil {
		t.Fatal("expected error for nil option in CheckConflictInVpcCidr")
	}
}

func TestFindOverlappingIPv4CIDRs(t *testing.T) {
	vpc := &zec.VpcInfo{
		CidrBlock:           strPtr("10.0.0.0/16"),
		SecondaryCidrBlocks: []string{"172.16.0.0/16"},
	}
	occupied := collectZECVpcCIDRs(vpc)

	target, err := parseIPv4CIDR("10.0.1.0/24")
	if err != nil {
		t.Fatalf("parseIPv4CIDR err: %v", err)
	}
	if conflicts := findOverlappingIPv4CIDRs(target, occupied); !slices.Equal(conflicts, []string{"10.0.0.0/16"}) {
		t.Fatalf("unexpected conflicts: %v", conflicts)
	}

	nonOverlap, err := parseIPv4CIDR("10.96.0.0/16")
	if err != nil {
		t.Fatalf("parseIPv4CIDR err: %v", err)
	}
	if conflicts := findOverlappingIPv4CIDRs(nonOverlap, occupied); len(conflicts) != 0 {
		t.Fatalf("expected no conflicts, got %v", conflicts)
	}
}

func TestInitCloudClusterDefaultInfo(t *testing.T) {
	mgr := &CloudInfoManager{}
	cls := &proto.Cluster{ClusterID: "BCS-K8S-10003"}
	opt := &cloudprovider.InitClusterConfigOption{
		Cloud: &proto.Cloud{CloudID: cloudName, CloudProvider: cloudName},
	}

	if err := mgr.InitCloudClusterDefaultInfo(cls, opt); err != nil {
		t.Fatalf("InitCloudClusterDefaultInfo err: %v", err)
	}
	if cls.ManageType != common.ClusterManageTypeManaged {
		t.Fatalf("ManageType = %q, want %q", cls.ManageType, common.ClusterManageTypeManaged)
	}
	if cls.NetworkType != common.ClusterUnderlayNetwork {
		t.Fatalf("NetworkType = %q, want %q", cls.NetworkType, common.ClusterUnderlayNetwork)
	}
	if cls.ClusterAdvanceSettings == nil || cls.ClusterAdvanceSettings.NetworkType != "VPC_NATIVE" {
		t.Fatalf("unexpected ClusterAdvanceSettings: %+v", cls.ClusterAdvanceSettings)
	}
	if cls.ClusterAdvanceSettings.ClusterConnectSetting == nil {
		t.Fatal("expected ClusterConnectSetting initialized")
	}
}

func TestBuildCreateClusterTask(t *testing.T) {
	options.SetGlobalCMOptions(&options.ClusterManagerOptions{})

	taskMgrInstance := newtask()
	works := taskMgrInstance.GetAllTask()
	for _, step := range []string{
		createZKSClusterStep.StepMethod,
		checkZKSClusterStatusStep.StepMethod,
		registerZKSClusterKubeConfigStep.StepMethod,
	} {
		if _, ok := works[step]; !ok {
			t.Fatalf("missing task handler %s", step)
		}
	}

	cls := &proto.Cluster{
		ClusterID: "BCS-K8S-10004",
		ProjectID: "proj-1",
		Provider:  cloudName,
	}
	opt := &cloudprovider.CreateClusterOption{
		Cloud:    &proto.Cloud{CloudID: cloudName, CloudProvider: cloudName},
		Operator: "tester",
	}

	task, err := taskMgrInstance.BuildCreateClusterTask(cls, opt)
	if err != nil {
		t.Fatalf("BuildCreateClusterTask returned err: %v", err)
	}

	wantSteps := []string{
		createZKSClusterStep.StepMethod,
		checkZKSClusterStatusStep.StepMethod,
		registerZKSClusterKubeConfigStep.StepMethod,
		cloudprovider.WatchTask,
	}
	if len(task.StepSequence) != len(wantSteps) {
		t.Fatalf("StepSequence = %v, want %v", task.StepSequence, wantSteps)
	}
	for i, stepName := range wantSteps {
		if task.StepSequence[i] != stepName {
			t.Fatalf("StepSequence[%d] = %q, want %q", i, task.StepSequence[i], stepName)
		}
		if _, ok := task.Steps[stepName]; !ok {
			t.Fatalf("missing step definition for %q", stepName)
		}
	}
	if task.CurrentStep != wantSteps[0] {
		t.Fatalf("CurrentStep = %q, want %q", task.CurrentStep, wantSteps[0])
	}
	if task.CommonParams[cloudprovider.JobTypeKey.String()] != cloudprovider.CreateClusterJob.String() {
		t.Fatalf("unexpected JobType param: %q", task.CommonParams[cloudprovider.JobTypeKey.String()])
	}
	if _, err = taskMgrInstance.BuildCreateClusterTask(nil, opt); err == nil {
		t.Fatal("expected error for nil cluster")
	}
	if _, err = taskMgrInstance.BuildCreateClusterTask(cls, nil); err == nil {
		t.Fatal("expected error for nil option")
	}
}

func TestBuildDeleteClusterTask(t *testing.T) {
	taskMgrInstance := newtask()
	works := taskMgrInstance.GetAllTask()
	for _, step := range []string{
		deleteZKSClusterStep.StepMethod,
		cleanClusterDBInfoStep.StepMethod,
	} {
		if _, ok := works[step]; !ok {
			t.Fatalf("missing task handler %s", step)
		}
	}

	cls := &proto.Cluster{
		ClusterID: "BCS-K8S-10005",
		ProjectID: "proj-1",
		Provider:  cloudName,
		SystemID:  "zks-cls-789",
	}
	opt := &cloudprovider.DeleteClusterOption{
		Cloud:    &proto.Cloud{CloudID: cloudName, CloudProvider: cloudName},
		Operator: "tester",
	}

	task, err := taskMgrInstance.BuildDeleteClusterTask(cls, opt)
	if err != nil {
		t.Fatalf("BuildDeleteClusterTask returned err: %v", err)
	}

	wantSteps := []string{
		deleteZKSClusterStep.StepMethod,
		cleanClusterDBInfoStep.StepMethod,
	}
	if !slices.Equal(task.StepSequence, wantSteps) {
		t.Fatalf("StepSequence = %v, want %v", task.StepSequence, wantSteps)
	}
	if task.CurrentStep != wantSteps[0] {
		t.Fatalf("CurrentStep = %q, want %q", task.CurrentStep, wantSteps[0])
	}
	if task.CommonParams[cloudprovider.JobTypeKey.String()] != cloudprovider.DeleteClusterJob.String() {
		t.Fatalf("unexpected JobType param: %q", task.CommonParams[cloudprovider.JobTypeKey.String()])
	}
	if _, err = taskMgrInstance.BuildDeleteClusterTask(nil, opt); err == nil {
		t.Fatal("expected error for nil cluster")
	}
	if _, err = taskMgrInstance.BuildDeleteClusterTask(cls, nil); err == nil {
		t.Fatal("expected error for nil option")
	}
}

// mockZKS routes SDK requests to a local TLS endpoint.
func mockZKS(t *testing.T, response string) cloudprovider.CommonOption {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, response)
	}))
	oldTransport := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	t.Cleanup(func() {
		http.DefaultTransport = oldTransport
		server.Close()
	})
	return cloudprovider.CommonOption{
		Account: &proto.Account{SecretID: "test-id", SecretKey: "test-key"},
		CommonConf: cloudprovider.CloudConf{
			CloudInternalEnable: true,
			CloudDomain:         strings.TrimPrefix(server.URL, "https://"),
		},
	}
}

func TestGetCloudRegions(t *testing.T) {
	opt := mockZKS(t, `{"response":{"regions":[null,{"regionId":"bad id"},
		{"regionId":"ap-sg","regionName":"Singapore"},{"regionId":"us-west"}]}}`)
	regions, err := (&NodeManager{}).GetCloudRegions(&opt)
	if err != nil || len(regions) != 2 {
		t.Fatalf("GetCloudRegions returned %v, %v", regions, err)
	}
	for _, region := range regions {
		if region.RegionState != "AVAILABLE" {
			t.Fatalf("unexpected region state: %v", region)
		}
	}
	if regions[0].RegionName != "Singapore" || regions[1].RegionName != "us-west" {
		t.Fatalf("unexpected region names: %v", regions)
	}
}

func TestGetClusterValidation(t *testing.T) {
	mgr := &Cluster{}
	opt := &cloudprovider.GetClusterOption{CommonOption: mockZKS(t, `{"response":{"cluster":{"clusterId":"zks-1"}}}`),
		Cluster: &proto.Cluster{}}
	for _, tc := range []struct {
		name string
		id   string
		opt  *cloudprovider.GetClusterOption
	}{
		{"empty ID", "", opt},
		{"invalid ID", "bad id", opt},
		{"nil option", "zks-1", nil},
		{"nil cluster", "zks-1", &cloudprovider.GetClusterOption{CommonOption: opt.CommonOption}},
		{"nil account", "zks-1", &cloudprovider.GetClusterOption{Cluster: opt.Cluster}},
		{"invalid credentials", "zks-1", &cloudprovider.GetClusterOption{Cluster: opt.Cluster,
			CommonOption: cloudprovider.CommonOption{Account: &proto.Account{SecretID: "test-id"}}}},
		{"mismatched response", "zks-2", opt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if cls, err := mgr.GetCluster(tc.id, tc.opt); cls != nil || err == nil {
				t.Fatalf("expected GetCluster to fail, got %v, %v", cls, err)
			}
		})
	}
}

type clusterCredentialStore struct {
	store.ClusterManagerModel
	server string
}

func (s clusterCredentialStore) GetClusterCredential(_ context.Context, id string) (*proto.ClusterCredential, bool, error) {
	if id != "BCS-K8S-10001" || s.server == "" {
		return nil, false, nil
	}
	return &proto.ClusterCredential{ConnectMode: modules.BCSConnectModeDirect, ServerAddress: s.server}, true, nil
}

func TestGetCluster(t *testing.T) {
	oldOpts := options.GetGlobalCMOptions()
	options.SetGlobalCMOptions(&options.ClusterManagerOptions{})
	oldModel := cloudprovider.GetStorageModel()
	t.Cleanup(func() {
		options.SetGlobalCMOptions(oldOpts)
		cloudprovider.InitStorageModel(oldModel)
	})
	opt := mockZKS(t, `{"response":{"cluster":{"clusterId":"zks-1","currentVersion":"1.31.0",
		"endpointPublicAccess":false,"natGatewayEnabled":false,"vpcId":"vpc-1"}}}`)
	for _, tc := range []struct {
		name, nodes, runtime, version string
		k8sStatus                     int
	}{
		{name: "missing credentials", runtime: "docker", version: "24.0"},
		{name: "empty cluster", nodes: "[]", runtime: "docker", version: "24.0"},
		{name: "k8s error degrades gracefully", nodes: "[]", k8sStatus: http.StatusInternalServerError, runtime: "docker", version: "24.0"},
		{name: "docker only", nodes: `[{"status":{"nodeInfo":{"containerRuntimeVersion":"docker://25.0"}}}]`, runtime: "docker", version: "25.0"},
		{name: "containerd preferred case-insensitive", nodes: `[{"status":{"nodeInfo":{"containerRuntimeVersion":"docker://25.0"}}},
		{"status":{"nodeInfo":{"containerRuntimeVersion":"Containerd://1.7.0"}}}]`, runtime: "containerd", version: "1.7.0"},
		{name: "malformed or unsupported runtimes preserved", nodes: `[{"status":{"nodeInfo":{"containerRuntimeVersion":"containerd://"}}},
		{"status":{"nodeInfo":{"containerRuntimeVersion":"cri-o://1.28.0"}}}]`, runtime: "docker", version: "24.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := clusterCredentialStore{}
			if tc.nodes != "" {
				status := tc.k8sStatus
				if status == 0 {
					status = http.StatusOK
				}
				server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(status)
					if status == http.StatusOK {
						_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"NodeList","items":`+tc.nodes+`}`)
					}
				}))
				defer server.Close()
				model.server = server.URL
			}
			cloudprovider.InitStorageModel(model)
			module := &proto.ClusterModule{WorkerModuleID: "202", WorkerModuleName: "workers"}
			cls := &proto.Cluster{
				ClusterID: "BCS-K8S-10001", NetworkType: "overlay",
				ClusterBasicSettings: &proto.ClusterBasicSetting{
					ClusterLevel: "zks.std",
					Module:       module,
				},
				NetworkSettings: &proto.NetworkSetting{
					ServiceIPv4CIDR: "127.0.0.0/24",
					MaxServiceNum:   256,
					EniSubnetIDs:    []string{"pod-1"},
				},
				ClusterAdvanceSettings: &proto.ClusterAdvanceSetting{
					ContainerRuntime: "docker", RuntimeVersion: "24.0",
					ClusterConnectSetting: &proto.ClusterConnectSetting{IsExtranet: true, SecurityGroup: "sg-keep"},
				},
				ExtraInfo: map[string]string{
					"apiServer":   "https://127.0.0.1:6443",
					"projectCode": "demo",
				},
			}
			got, err := (&Cluster{}).GetCluster("zks-1", &cloudprovider.GetClusterOption{CommonOption: opt, Cluster: cls})
			if err != nil || got != cls {
				t.Fatalf("GetCluster did not return the original cluster: %v", err)
			}
			advance := got.ClusterAdvanceSettings
			if got.ClusterBasicSettings.Version != "1.31.0" || got.VpcID != "vpc-1" ||
				got.NetworkType != common.ClusterUnderlayNetwork || advance.NetworkType != "VPC_NATIVE" ||
				advance.ClusterConnectSetting.IsExtranet || got.ExtraInfo["natGatewayEnabled"] != "false" {
				t.Fatal("GetCluster did not refresh ZKS metadata")
			}
			if got.ClusterBasicSettings.Module != module || got.ClusterBasicSettings.ClusterLevel != "zks.std" ||
				got.NetworkSettings.ServiceIPv4CIDR != "127.0.0.0/24" || got.NetworkSettings.MaxServiceNum != 256 ||
				!slices.Equal(got.NetworkSettings.EniSubnetIDs, []string{"pod-1"}) ||
				advance.ClusterConnectSetting.SecurityGroup != "sg-keep" ||
				got.ExtraInfo["apiServer"] != "https://127.0.0.1:6443" || got.ExtraInfo["projectCode"] != "demo" {
				t.Fatalf("GetCluster lost pre-populated DB fields on partial refresh: %+v", got)
			}
			if advance.ContainerRuntime != tc.runtime || advance.RuntimeVersion != tc.version {
				t.Fatalf("unexpected runtime: %s://%s", advance.ContainerRuntime, advance.RuntimeVersion)
			}
		})
	}
}

type mockClusterStore struct {
	store.ClusterManagerModel
	clusters map[string]*proto.Cluster
}

func (s mockClusterStore) GetCluster(_ context.Context, id string) (*proto.Cluster, error) {
	cls, ok := s.clusters[id]
	if !ok {
		return nil, io.EOF
	}
	return cls, nil
}

func TestNodePoolResourceQueries(t *testing.T) {
	t.Run("ListNodeInstanceType", func(t *testing.T) {
		opt := mockZKS(t, `{"response":{"instanceTypeQuotaSet":[
			{"zoneId":"ap-sg-1a","instanceType":"z2a.cpu.4","instanceTypeName":"4C8G","cpuCount":4,"memory":8,"withStock":true},
			{"zoneId":"ap-sg-1a","instanceType":"z2a.cpu.2","instanceTypeName":"2C4G","cpuCount":2,"memory":4,"withStock":false}
		]}}`)
		nm := &NodeManager{}
		items, err := nm.ListNodeInstanceType(context.Background(), cloudprovider.InstanceInfo{
			Region: "ap-sg-1", Zone: "ap-sg-1a",
		}, &opt)
		if err != nil || len(items) != 2 {
			t.Fatalf("ListNodeInstanceType returned %v, %v", items, err)
		}
		if items[0].NodeType != "z2a.cpu.2" || items[0].Status != common.InstanceSoldOut ||
			items[1].NodeType != "z2a.cpu.4" || items[1].Status != common.InstanceSell {
			t.Fatalf("unexpected sorted instance types: %+v", items)
		}
	})

	t.Run("ListDiskTypes", func(t *testing.T) {
		opt := mockZKS(t, `{"response":{"categoryZoneSet":[
			{"zoneId":"ap-sg-1a","categorySet":["Basic NVMe SSD","Standard NVMe SSD"]}
		]}}`)
		disks, err := (&NodeManager{}).ListDiskTypes(nil, []string{"ap-sg-1a"}, "", 0, 0, &opt)
		if err != nil || len(disks) != 2 || disks[0].DiskType != api.DiskCategoryStandardNVMeSSD {
			t.Fatalf("unexpected disk types: %+v, err=%v", disks, err)
		}
	})

	t.Run("ListKeyPairs", func(t *testing.T) {
		opt := mockZKS(t, `{"response":{"totalCount":1,"dataSet":[
			{"keyId":"key-123","keyName":"prod-key","keyDescription":"ops"}
		]}}`)
		keys, err := (&NodeManager{}).ListKeyPairs(&cloudprovider.ListNetworksOption{CommonOption: opt})
		if err != nil || len(keys) != 1 || keys[0].KeyID != "key-123" || keys[0].KeyName != "prod-key" {
			t.Fatalf("unexpected key pairs: %+v, err=%v", keys, err)
		}
	})

	t.Run("ListOsImage and ListRuntimeInfo", func(t *testing.T) {
		oldModel := cloudprovider.GetStorageModel()
		t.Cleanup(func() { cloudprovider.InitStorageModel(oldModel) })
		cloudprovider.InitStorageModel(mockClusterStore{
			clusters: map[string]*proto.Cluster{
				"BCS-K8S-20001": {ClusterID: "BCS-K8S-20001", SystemID: "zks-cls-20001", Status: common.StatusRunning},
			},
		})
		opt := mockZKS(t, `{"response":{
			"images":[{"imageId":"img-ubuntu-1","imageName":"Ubuntu 22.04 ZKS","osName":"Ubuntu 22.04","osDistro":"Ubuntu","osVersion":"22.04","minSystemDiskSize":40}],
			"runtimes":[{"name":"containerd","version":"1.7.13","defaultVersion":false},{"name":"containerd","version":"1.7.20","defaultVersion":true}]
		}}`)

		clsMgr := &Cluster{}
		images, err := clsMgr.ListOsImage(common.PublicImageProvider, "BCS-K8S-20001", &opt)
		if err != nil || len(images) != 1 || images[0].ImageID != "img-ubuntu-1" ||
			images[0].OsCustomizeType != "minSystemDiskSize=40" {
			t.Fatalf("unexpected images: %+v, err=%v", images, err)
		}
		// Non-public provider returns empty so ALL fan-out does not duplicate results.
		emptyImages, err := clsMgr.ListOsImage(common.MarketImageProvider, "BCS-K8S-20001", &opt)
		if err != nil || len(emptyImages) != 0 {
			t.Fatalf("expected empty non-public images, got %+v, %v", emptyImages, err)
		}

		rts, err := (&NodeManager{}).ListRuntimeInfo(&cloudprovider.ListRuntimeInfoOption{
			CommonOption: opt,
			Cluster:      &proto.Cluster{SystemID: "zks-cls-20001"},
		})
		if err != nil || !slices.Equal(rts["containerd"], []string{"1.7.20", "1.7.13"}) {
			t.Fatalf("unexpected runtimes: %+v, err=%v", rts, err)
		}
	})
}

func TestNodePoolValidate(t *testing.T) {
	oldOpts := options.GetGlobalCMOptions()
	oldModel := cloudprovider.GetStorageModel()
	t.Cleanup(func() {
		options.SetGlobalCMOptions(oldOpts)
		cloudprovider.InitStorageModel(oldModel)
	})
	cmOpts := &options.ClusterManagerOptions{}
	cmOpts.Encrypt.Enabled = true
	options.SetGlobalCMOptions(cmOpts)
	cloudprovider.InitStorageModel(mockClusterStore{
		clusters: map[string]*proto.Cluster{
			"BCS-K8S-20001": {ClusterID: "BCS-K8S-20001", SystemID: "zks-cls-20001", Status: common.StatusRunning},
		},
	})

	opt := mockZKS(t, `{"response":{
		"images":[{"imageId":"img-ubuntu-1","minSystemDiskSize":40}],
		"runtimes":[{"name":"containerd","version":"1.7.20","defaultVersion":true}]
	}}`)
	v := &CloudValidateManager{}
	acc := opt.Account

	if err := v.ListKeyPairsValidate(&proto.ListKeyPairsRequest{}, acc); err != nil {
		t.Fatalf("ListKeyPairsValidate err: %v", err)
	}
	if err := v.ListInstanceTypeValidate(&proto.ListCloudInstanceTypeRequest{Zone: "ap-sg-1a"}, acc); err != nil {
		t.Fatalf("ListInstanceTypeValidate err: %v", err)
	}
	if err := v.ListInstanceTypeValidate(&proto.ListCloudInstanceTypeRequest{}, acc); err == nil {
		t.Fatal("expected error when both zone and region are empty")
	}
	if err := v.ListCloudOsImageValidate(&proto.ListCloudOsImageRequest{ClusterID: "BCS-K8S-20001"}, acc); err != nil {
		t.Fatalf("ListCloudOsImageValidate err: %v", err)
	}
	if err := v.ListCloudOsImageValidate(&proto.ListCloudOsImageRequest{}, acc); err == nil {
		t.Fatal("expected error when clusterID is empty")
	}

	validReq := func() *proto.CreateNodeGroupRequest {
		return &proto.CreateNodeGroupRequest{
			Name:      "worker-pool-1",
			ClusterID: "BCS-K8S-20001",
			Region:    "ap-sg-1",
			NodeOS:    "img-ubuntu-1",
			AutoScaling: &proto.AutoScalingGroup{
				Zones:       []string{"ap-sg-1a"},
				SubnetIDs:   []string{"subnet-1"},
				MinSize:     0,
				MaxSize:     10,
				DesiredSize: 2,
			},
			LaunchTemplate: &proto.LaunchConfiguration{
				InstanceType:     "z2a.cpu.4",
				SecurityGroupIDs: []string{"sg-1"},
				SystemDisk:       &proto.DataDisk{DiskType: api.DiskCategoryStandardNVMeSSD, DiskSize: "50"},
				KeyPair:          &proto.KeyInfo{KeyID: "key-123"},
			},
			NodeTemplate: &proto.NodeTemplate{
				Runtime: &proto.RunTimeInfo{ContainerRuntime: "containerd", RuntimeVersion: "1.7.20"},
			},
		}
	}

	if err := v.CreateNodeGroupValidate(validReq(), &opt); err != nil {
		t.Fatalf("expected valid CreateNodeGroupValidate, got %v", err)
	}

	// Size > 50 rejected
	reqOverCap := validReq()
	reqOverCap.AutoScaling.MaxSize = 51
	if err := v.CreateNodeGroupValidate(reqOverCap, &opt); err == nil {
		t.Fatal("expected error for maxSize > 50")
	}

	// Both keyPair and password rejected
	reqBothLogin := validReq()
	reqBothLogin.LaunchTemplate.InitLoginPassword = "Pass1234!"
	if err := v.CreateNodeGroupValidate(reqBothLogin, &opt); err == nil {
		t.Fatal("expected error when both keyPair and password set")
	}

	// System disk smaller than image minSystemDiskSize rejected
	reqSmallDisk := validReq()
	reqSmallDisk.LaunchTemplate.SystemDisk.DiskSize = "20"
	if err := v.CreateNodeGroupValidate(reqSmallDisk, &opt); err == nil {
		t.Fatal("expected error when systemDisk < image minSystemDiskSize")
	}
}

func TestNodeGroupManagerAndTasks(t *testing.T) {
	oldModel := cloudprovider.GetStorageModel()
	t.Cleanup(func() { cloudprovider.InitStorageModel(oldModel) })
	cloudprovider.InitStorageModel(nil)

	taskMgrInstance := newtask()
	works := taskMgrInstance.GetAllTask()
	for _, step := range []string{
		createZKSNodeGroupStep.StepMethod,
		checkZKSNodeGroupStatusStep.StepMethod,
		updateZKSNodeGroupStep.StepMethod,
		scaleZKSNodeGroupStep.StepMethod,
		checkZKSScaleNodesStep.StepMethod,
		cleanZKSNodeGroupNodesStep.StepMethod,
		deleteZKSNodeGroupStep.StepMethod,
	} {
		if _, ok := works[step]; !ok {
			t.Fatalf("missing nodegroup task handler %s", step)
		}
	}

	cls := &proto.Cluster{ClusterID: "BCS-K8S-30001", ProjectID: "proj-1", Provider: cloudName}
	cloud := &proto.Cloud{CloudID: cloudName, CloudProvider: cloudName}
	group := &proto.NodeGroup{
		NodeGroupID:      "BCS-NG-30001",
		CloudNodeGroupID: "np-30001",
		Name:             "worker-pool-1",
		ClusterID:        cls.ClusterID,
		ProjectID:        cls.ProjectID,
		Provider:         cloudName,
		Creator:          "tester",
		Updater:          "tester",
		AutoScaling: &proto.AutoScalingGroup{
			MinSize:     0,
			MaxSize:     20,
			DesiredSize: 2,
		},
	}

	createTask, err := taskMgrInstance.BuildCreateNodeGroupTask(group, &cloudprovider.CreateNodeGroupOption{Cluster: cls})
	if err != nil || createTask.StepSequence[0] != createZKSNodeGroupStep.StepMethod ||
		createTask.StepSequence[1] != checkZKSNodeGroupStatusStep.StepMethod {
		t.Fatalf("unexpected create nodegroup task: %+v, err=%v", createTask, err)
	}

	scaleTask, err := taskMgrInstance.BuildUpdateDesiredNodesTask(3, group, &cloudprovider.UpdateDesiredNodeOption{
		Cluster: cls, Operator: "tester", Manual: true,
	})
	if err != nil || !slices.Equal(scaleTask.StepSequence, []string{
		scaleZKSNodeGroupStep.StepMethod, checkZKSScaleNodesStep.StepMethod,
	}) || scaleTask.CommonParams[cloudprovider.ScalingNodesNumKey.String()] != "3" {
		t.Fatalf("unexpected scale task: %+v, err=%v", scaleTask, err)
	}

	cleanTask, err := taskMgrInstance.BuildCleanNodesInGroupTask([]*proto.Node{
		{NodeID: "inst-1", InnerIP: "10.0.0.1"},
	}, group, &cloudprovider.CleanNodesOption{Cluster: cls, Cloud: cloud, Operator: "tester"})
	if err != nil || cleanTask.CommonParams[cloudprovider.NodeIPsKey.String()] != "10.0.0.1" {
		t.Fatalf("unexpected clean task: %+v, err=%v", cleanTask, err)
	}

	delTask, err := taskMgrInstance.BuildDeleteNodeGroupTask(group, nil, &cloudprovider.DeleteNodeGroupOption{
		Cluster: cls, Operator: "tester",
	})
	if err != nil || delTask.StepSequence[0] != deleteZKSNodeGroupStep.StepMethod {
		t.Fatalf("unexpected delete task: %+v, err=%v", delTask, err)
	}

	updTask, err := taskMgrInstance.BuildUpdateNodeGroupTask(group, &cloudprovider.CommonOption{})
	if err != nil || !slices.Equal(updTask.StepSequence, []string{updateZKSNodeGroupStep.StepMethod}) {
		t.Fatalf("unexpected update task: %+v, err=%v", updTask, err)
	}

	// UpdateDesiredNodes delta & bounds
	ngMgr := &NodeGroup{}
	scaleOpt := &cloudprovider.UpdateDesiredNodeOption{Cluster: cls, Cloud: cloud}
	resp, err := ngMgr.UpdateDesiredNodes(5, group, scaleOpt)
	if err != nil || resp.ScalingUp != 3 {
		t.Fatalf("UpdateDesiredNodes(5) = %+v, %v; want ScalingUp=3", resp, err)
	}
	if _, err = ngMgr.UpdateDesiredNodes(2, group, scaleOpt); err == nil {
		t.Fatal("expected error when desired <= current")
	}
	if _, err = ngMgr.UpdateDesiredNodes(51, group, scaleOpt); err == nil {
		t.Fatal("expected error when desired > 50")
	}
	if _, err = ngMgr.UpdateDesiredNodes(21, group, scaleOpt); err == nil {
		t.Fatal("expected error when desired > maxSize")
	}

	// CheckClusterCidrAvailable delegates CIDR check to ZKS
	clsMgrInstance := &Cluster{}
	if ok, err := clsMgrInstance.CheckClusterCidrAvailable(cls, &cloudprovider.CheckClusterCIDROption{}); !ok || err != nil {
		t.Fatalf("CheckClusterCidrAvailable = (%v, %v); want (true, nil)", ok, err)
	}
}
