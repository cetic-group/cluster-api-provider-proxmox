/*
Copyright 2023-2026 IONOS Cloud.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package scheduler

import (
	"context"
	"fmt"
	"testing"

	"github.com/luthermonson/go-proxmox"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrav1 "github.com/ionos-cloud/cluster-api-provider-proxmox/api/v1alpha2"
	"github.com/ionos-cloud/cluster-api-provider-proxmox/pkg/kubernetes/ipam"
	"github.com/ionos-cloud/cluster-api-provider-proxmox/pkg/proxmox/proxmoxtest"
	"github.com/ionos-cloud/cluster-api-provider-proxmox/pkg/scope"
)

type fakeResourceClient map[string]uint64

func (c fakeResourceClient) GetReservableMemoryBytes(_ context.Context, nodeName string, _ int64) (uint64, error) {
	return c[nodeName], nil
}

func miBytes(in int32) uint64 {
	return uint64(in) * 1024 * 1024
}

func TestSelectNode(t *testing.T) {
	allowedNodes := []string{"pve1", "pve2", "pve3"}
	var locations []infrav1.NodeLocation
	var requestMiB = int32(8)
	availableMem := map[string]uint64{
		"pve1": miBytes(20),
		"pve2": miBytes(30),
		"pve3": miBytes(15),
	}

	expectedNodes := []string{
		// initial round-robin: everyone has enough memory
		"pve2", "pve1", "pve3",
		// second round-robin: pve3 out of memory
		"pve2", "pve1", "pve2",
	}

	for i, expectedNode := range expectedNodes {
		t.Run(fmt.Sprintf("round %d", i+1), func(t *testing.T) {
			proxmoxMachine := &infrav1.ProxmoxMachine{
				Spec: infrav1.ProxmoxMachineSpec{
					MemoryMiB: &requestMiB,
				},
			}

			client := fakeResourceClient(availableMem)

			node, err := selectNode(context.Background(), client, proxmoxMachine, locations, allowedNodes, &infrav1.SchedulerHints{})
			require.NoError(t, err)
			require.Equal(t, expectedNode, node)

			require.Greater(t, availableMem[node], miBytes(requestMiB))
			availableMem[node] -= miBytes(requestMiB)

			locations = append(locations, infrav1.NodeLocation{Node: node})
		})
	}

	t.Run("out of memory", func(t *testing.T) {
		proxmoxMachine := &infrav1.ProxmoxMachine{
			Spec: infrav1.ProxmoxMachineSpec{
				MemoryMiB: &requestMiB,
			},
		}

		client := fakeResourceClient(availableMem)

		node, err := selectNode(context.Background(), client, proxmoxMachine, locations, allowedNodes, &infrav1.SchedulerHints{})
		require.ErrorAs(t, err, &InsufficientMemoryError{})
		require.Empty(t, node)

		expectMem := map[string]uint64{
			"pve1": miBytes(4), // 20 - 8 x 2
			"pve2": miBytes(6), // 30 - 8 x 3
			"pve3": miBytes(7), // 15 - 8 x 1
		}
		require.Equal(t, expectMem, availableMem)
	})
}

func TestSelectNodeEvenlySpread(t *testing.T) {
	// Verify that VMs are scheduled evenly across nodes when memory allows
	allowedNodes := []string{"pve1", "pve2", "pve3"}
	var locations []infrav1.NodeLocation
	var requestMiB = int32(8)
	availableMem := map[string]uint64{
		"pve1": miBytes(25), // enough for 3 VMs
		"pve2": miBytes(35), // enough for 4 VMs
		"pve3": miBytes(15), // enough for 1 VM
	}

	expectedNodes := []string{
		// initial round-robin: everyone has enough memory
		"pve2", "pve1", "pve3",
		// second round-robin: pve3 out of memory
		"pve2", "pve1", "pve2",
		// third round-robin: pve1 and pve2 has room for one more VM each
		"pve1", "pve2",
	}

	for i, expectedNode := range expectedNodes {
		t.Run(fmt.Sprintf("round %d", i+1), func(t *testing.T) {
			proxmoxMachine := &infrav1.ProxmoxMachine{
				Spec: infrav1.ProxmoxMachineSpec{
					MemoryMiB: &requestMiB,
				},
			}

			client := fakeResourceClient(availableMem)

			node, err := selectNode(context.Background(), client, proxmoxMachine, locations, allowedNodes, &infrav1.SchedulerHints{})
			require.NoError(t, err)
			require.Equal(t, expectedNode, node)

			require.Greater(t, availableMem[node], miBytes(requestMiB))
			availableMem[node] -= miBytes(requestMiB)

			locations = append(locations, infrav1.NodeLocation{Node: node})
		})
	}

	t.Run("out of memory", func(t *testing.T) {
		proxmoxMachine := &infrav1.ProxmoxMachine{
			Spec: infrav1.ProxmoxMachineSpec{
				MemoryMiB: &requestMiB,
			},
		}

		client := fakeResourceClient(availableMem)

		node, err := selectNode(context.Background(), client, proxmoxMachine, locations, allowedNodes, &infrav1.SchedulerHints{})
		require.ErrorAs(t, err, &InsufficientMemoryError{})
		require.Empty(t, node)

		expectMem := map[string]uint64{
			"pve1": miBytes(1), // 25 - 8 x 3
			"pve2": miBytes(3), // 35 - 8 x 4
			"pve3": miBytes(7), // 15 - 8 x 1
		}
		require.Equal(t, expectMem, availableMem)
	})
}

func TestScheduleVM(t *testing.T) {
	ctrlClient := setupClient()
	require.NotNil(t, ctrlClient)

	ipamHelper := &ipam.Helper{}

	proxmoxCluster := infrav1.ProxmoxCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: "bar",
		},
		Spec: infrav1.ProxmoxClusterSpec{
			AllowedNodes: []string{"pve1", "pve2", "pve3"},
		},
		Status: infrav1.ProxmoxClusterStatus{
			NodeLocations: &infrav1.NodeLocations{
				ControlPlane: []infrav1.NodeLocation{},
				Workers: []infrav1.NodeLocation{
					{
						Node: "pve1",
						Machine: corev1.LocalObjectReference{
							Name: "foo-machine",
						},
					},
				},
			},
		},
	}

	err := ctrlClient.Create(context.Background(), &proxmoxCluster)
	require.NoError(t, err)

	// another worker of the cluster already runs on pve1
	require.NoError(t, ctrlClient.Create(context.Background(), placedMachine("other-machine", "", "pve1", 0, false)))

	proxmoxMachine := &infrav1.ProxmoxMachine{
		ObjectMeta: metav1.ObjectMeta{
			Name: "foo-machine",
			Labels: map[string]string{
				"cluster.x-k8s.io/cluster-name": "bar",
			},
		},
		Spec: infrav1.ProxmoxMachineSpec{
			MemoryMiB: new(int32(10)),
		},
	}

	fakeProxmoxClient := proxmoxtest.NewMockClient(t)

	cluster := &clusterv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "bar",
			Namespace: "default",
		},
	}
	machineScope, err := scope.NewMachineScope(scope.MachineScopeParams{
		Client: ctrlClient,
		Machine: &clusterv1.Machine{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "foo-machine",
				Namespace: "default",
			},
		},
		Cluster: cluster,
		InfraCluster: &scope.ClusterScope{
			Cluster:        cluster,
			ProxmoxCluster: &proxmoxCluster,
			ProxmoxClient:  fakeProxmoxClient,
		},
		ProxmoxMachine: proxmoxMachine,
		IPAMHelper:     ipamHelper,
	})
	require.NoError(t, err)

	fakeProxmoxClient.EXPECT().GetReservableMemoryBytes(context.Background(), "pve1", int64(100)).Return(miBytes(60), nil)
	fakeProxmoxClient.EXPECT().GetReservableMemoryBytes(context.Background(), "pve2", int64(100)).Return(miBytes(20), nil)
	fakeProxmoxClient.EXPECT().GetReservableMemoryBytes(context.Background(), "pve3", int64(100)).Return(miBytes(20), nil)

	node, err := ScheduleVM(context.Background(), machineScope)
	require.NoError(t, err)
	require.Equal(t, "pve2", node)
}

// placedMachine returns a ProxmoxMachine of the cluster "bar" in the namespace "default",
// recorded on node (status) with the given VMID (0 = no VM yet), in the MachineSet setName
// (worker without MachineSet if empty).
func placedMachine(name, setName, node string, vmID int64, controlPlane bool) *infrav1.ProxmoxMachine {
	labels := map[string]string{clusterv1.ClusterNameLabel: "bar"}
	if setName != "" {
		labels[clusterv1.MachineSetNameLabel] = setName
	}
	if controlPlane {
		labels[clusterv1.MachineControlPlaneLabel] = ""
	}
	m := &infrav1.ProxmoxMachine{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", Labels: labels},
		Status:     infrav1.ProxmoxMachineStatus{ProxmoxNode: new(node)},
	}
	if vmID > 0 {
		m.Spec.VirtualMachineID = new(vmID)
	}
	return m
}

// scheduleScope builds the scope of a new machine "new-machine" (MachineSet setName, worker
// unless controlPlane) of the cluster "bar", whose other ProxmoxMachines are existing.
// The status node locations of the ProxmoxCluster are set to staleStatus.
func scheduleScope(t *testing.T, pmClient *proxmoxtest.MockClient, setName string, controlPlane bool,
	staleStatus *infrav1.NodeLocations, existing ...*infrav1.ProxmoxMachine,
) *scope.MachineScope {
	t.Helper()
	objs := make([]client.Object, 0, len(existing))
	for _, m := range existing {
		objs = append(objs, m)
	}
	ctrlClient := fake.NewClientBuilder().WithScheme(setupClient().Scheme()).WithObjects(objs...).Build()
	self := placedMachine("new-machine", setName, "", 0, controlPlane)
	self.Status.ProxmoxNode = nil
	self.Spec.MemoryMiB = new(int32(10))
	machineLabels := map[string]string{clusterv1.ClusterNameLabel: "bar"}
	for k, v := range self.Labels {
		machineLabels[k] = v
	}
	cluster := &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "bar", Namespace: "default"}}
	proxmoxCluster := &infrav1.ProxmoxCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "bar", Namespace: "default"},
		Spec:       infrav1.ProxmoxClusterSpec{AllowedNodes: []string{"pve1", "pve2", "pve3"}},
		Status:     infrav1.ProxmoxClusterStatus{NodeLocations: staleStatus},
	}
	machineScope, err := scope.NewMachineScope(scope.MachineScopeParams{
		Client: ctrlClient,
		Machine: &clusterv1.Machine{
			ObjectMeta: metav1.ObjectMeta{Name: "new-machine", Namespace: "default", Labels: machineLabels},
		},
		Cluster: cluster,
		InfraCluster: &scope.ClusterScope{
			Cluster:        cluster,
			ProxmoxCluster: proxmoxCluster,
			ProxmoxClient:  pmClient,
		},
		ProxmoxMachine: self,
		IPAMHelper:     &ipam.Helper{},
	})
	require.NoError(t, err)
	return machineScope
}

// sameMemory makes the three nodes equally free, so only the VM count decides.
func sameMemory(pmClient *proxmoxtest.MockClient) {
	for _, n := range []string{"pve1", "pve2", "pve3"} {
		pmClient.EXPECT().GetReservableMemoryBytes(context.Background(), n, int64(100)).Return(miBytes(100), nil)
	}
}

func TestScheduleVMSpreadsTheMachineSetDuringARollout(t *testing.T) {
	pmClient := proxmoxtest.NewMockClient(t)
	sameMemory(pmClient)
	// Old MachineSet: 2 VMs on pve1 and pve2 (being replaced, not deleted yet).
	// New MachineSet: 1 VM on pve2 and 1 on pve3. The new machine must go to pve1, the node
	// without a VM of its MachineSet, even though the old MachineSet already uses it the most.
	ms := scheduleScope(t, pmClient, "new-set", false, nil,
		placedMachine("old-1", "old-set", "pve1", 0, false),
		placedMachine("old-2", "old-set", "pve1", 0, false),
		placedMachine("old-3", "old-set", "pve2", 0, false),
		placedMachine("old-4", "old-set", "pve2", 0, false),
		placedMachine("new-1", "new-set", "pve2", 0, false),
		placedMachine("new-2", "new-set", "pve3", 0, false),
	)
	node, err := ScheduleVM(context.Background(), ms)
	require.NoError(t, err)
	require.Equal(t, "pve1", node)
}

func TestScheduleVMIgnoresStaleStatusLocations(t *testing.T) {
	pmClient := proxmoxtest.NewMockClient(t)
	sameMemory(pmClient)
	// The status still lists two deleted machines on pve1; only pve2 and pve3 really host a VM.
	stale := &infrav1.NodeLocations{Workers: []infrav1.NodeLocation{
		{Node: "pve1", Machine: corev1.LocalObjectReference{Name: "gone-1"}},
		{Node: "pve1", Machine: corev1.LocalObjectReference{Name: "gone-2"}},
	}}
	ms := scheduleScope(t, pmClient, "set", false, stale,
		placedMachine("w-2", "set", "pve2", 0, false),
		placedMachine("w-3", "set", "pve3", 0, false),
	)
	node, err := ScheduleVM(context.Background(), ms)
	require.NoError(t, err)
	require.Equal(t, "pve1", node)
}

func TestScheduleVMIgnoresMachinesBeingDeleted(t *testing.T) {
	pmClient := proxmoxtest.NewMockClient(t)
	// w-1 and w-2 are being deleted (their finalizer keeps them): pve1 and pve2 are free.
	deleting1 := placedMachine("w-1", "set", "pve1", 0, false)
	deleting2 := placedMachine("w-2", "set", "pve1", 0, false)
	for _, m := range []*infrav1.ProxmoxMachine{deleting1, deleting2} {
		m.Finalizers = []string{infrav1.MachineFinalizer}
		m.DeletionTimestamp = new(metav1.Now())
	}
	pmClient.EXPECT().GetReservableMemoryBytes(context.Background(), "pve1", int64(100)).Return(miBytes(100), nil)
	pmClient.EXPECT().GetReservableMemoryBytes(context.Background(), "pve2", int64(100)).Return(miBytes(50), nil)
	pmClient.EXPECT().GetReservableMemoryBytes(context.Background(), "pve3", int64(100)).Return(miBytes(100), nil)
	ms := scheduleScope(t, pmClient, "set", false, nil,
		deleting1,
		deleting2,
		placedMachine("w-3", "set", "pve2", 0, false),
		placedMachine("w-4", "set", "pve3", 0, false),
	)

	node, err := ScheduleVM(context.Background(), ms)
	require.NoError(t, err)
	require.Equal(t, "pve1", node)
}

func TestScheduleVMUsesTheNodeProxmoxReports(t *testing.T) {
	pmClient := proxmoxtest.NewMockClient(t)
	sameMemory(pmClient)
	// w-1 was migrated from pve1 to pve3: its status still says pve1.
	pmClient.EXPECT().FindVMResource(context.Background(), uint64(101)).
		Return(&proxmox.ClusterResource{VMID: 101, Name: "w-1", Node: "pve3"}, nil)
	// The VMID of w-2 was reused by another VM: its status node is kept.
	pmClient.EXPECT().FindVMResource(context.Background(), uint64(102)).
		Return(&proxmox.ClusterResource{VMID: 102, Name: "someone-else", Node: "pve1"}, nil)
	ms := scheduleScope(t, pmClient, "set", false, nil,
		placedMachine("w-1", "set", "pve1", 101, false),
		placedMachine("w-2", "set", "pve2", 102, false),
	)
	node, err := ScheduleVM(context.Background(), ms)
	require.NoError(t, err)
	require.Equal(t, "pve1", node)
}

func TestScheduleVMSpreadsControlPlaneAgainstControlPlaneOnly(t *testing.T) {
	pmClient := proxmoxtest.NewMockClient(t)
	sameMemory(pmClient)
	ms := scheduleScope(t, pmClient, "", true, nil,
		placedMachine("cp-1", "", "pve1", 0, true),
		placedMachine("cp-2", "", "pve2", 0, true),
		placedMachine("w-1", "set", "pve3", 0, false),
		placedMachine("w-2", "set", "pve3", 0, false),
	)
	node, err := ScheduleVM(context.Background(), ms)
	require.NoError(t, err)
	require.Equal(t, "pve3", node)
}

func TestInsufficientMemoryError_Error(t *testing.T) {
	err := InsufficientMemoryError{
		node:      "pve1",
		available: 10,
		requested: 20,
	}
	require.Equal(t, "cannot reserve 20B of memory on node pve1: 10B available memory left", err.Error())
}

func setupClient() client.Client {
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(infrav1.AddToScheme(scheme))
	utilruntime.Must(infrav1.AddToScheme(scheme))

	fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
	return fakeClient
}
