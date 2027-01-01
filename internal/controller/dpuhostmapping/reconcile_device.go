package dpuhostmapping

import (
	"context"
	"errors"
	"fmt"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	dpuNodeByDeviceIndexField = "dpuhostmapping-dpu-node-device"
	dpuByDeviceIndexField     = "dpuhostmapping-dpu-device"
	mappingRoutingIndexField  = "dpuhostmapping-routing"
	mappingDeviceIndexField   = "dpuhostmapping-device"
	agentBMHIndexField        = "dpuhostmapping-agent-bmh"
	agentMachineIndexField    = "dpuhostmapping-agent-machine"
)

// Config changes and cache errors use this full pass. Use per-mapping
// deletes so disabling works with the operator's existing RBAC.
func (r *Reconciler) syncAll(ctx context.Context, enabled bool) error {
	var mappings operatorv1alpha1.DPUHostMappingList
	if err := r.List(ctx, &mappings); err != nil {
		return err
	}
	if !enabled {
		// The mappings are already in hand; delete each one instead of
		// re-reading it first.
		errs := make([]error, 0, len(mappings.Items))
		for i := range mappings.Items {
			errs = append(errs, client.IgnoreNotFound(r.Delete(ctx, &mappings.Items[i],
				client.Preconditions{UID: &mappings.Items[i].UID})))
		}
		return errors.Join(errs...)
	}
	var devices provisioningv1alpha1.DPUDeviceList
	if err := r.List(ctx, &devices); err != nil {
		return err
	}
	keys := sets.New[client.ObjectKey]()
	for i := range mappings.Items {
		keys.Insert(objectKey(&mappings.Items[i]))
		// A conflicting mapping can carry the name of a different device than
		// its immutable spec. Queue the spec device too so a full sync removes
		// the mapping after that device disappears, including across a restart.
		if name := mappings.Items[i].Spec.DPUDeviceName; name != "" {
			keys.Insert(client.ObjectKey{Namespace: mappings.Items[i].Namespace, Name: name})
		}
	}
	for i := range devices.Items {
		keys.Insert(objectKey(&devices.Items[i]))
	}
	errs := make([]error, 0, len(keys))
	for key := range keys {
		errs = append(errs, r.syncDevice(ctx, key))
	}
	return errors.Join(errs...)
}

// syncDevice reconciles exactly one DPUDevice into its DPUHostMapping.
func (r *Reconciler) syncDevice(ctx context.Context, key types.NamespacedName) error {
	var device provisioningv1alpha1.DPUDevice
	if err := r.Get(ctx, key, &device); err != nil {
		if apierrors.IsNotFound(err) {
			// The cache can lag a newly created device. Confirm the absence
			// through the API reader before deleting anything that depends on it.
			var current provisioningv1alpha1.DPUDevice
			apiErr := r.reader().Get(ctx, key, &current)
			if apiErr == nil {
				return nil
			}
			if !apierrors.IsNotFound(apiErr) {
				return apiErr
			}
			if err := r.deleteMapping(ctx, key); err != nil {
				return err
			}
			return r.deleteMappingsForDevice(ctx, key)
		}
		return err
	}
	obj, err := r.mappingForDevice(ctx, &device)
	if err != nil {
		return err
	}
	return r.syncMapping(ctx, obj)
}

func (r *Reconciler) mappingForDevice(ctx context.Context, device *provisioningv1alpha1.DPUDevice) (operatorv1alpha1.DPUHostMapping, error) {
	var obj operatorv1alpha1.DPUHostMapping
	nodes, err := r.nodesForDevice(ctx, objectKey(device))
	if err != nil {
		return obj, err
	}
	dpu, err := r.currentDPUForDevice(ctx, device)
	if err != nil {
		return obj, err
	}
	maintenance, err := r.holdForDevice(ctx, device, nodes)
	if err != nil {
		return obj, err
	}
	obj, err = r.mapDevice(ctx, device, dpu, nodes)
	if err != nil {
		return obj, err
	}
	applyHold(&obj, maintenance, dpu)
	return obj, nil
}

func (r *Reconciler) syncMapping(ctx context.Context, want operatorv1alpha1.DPUHostMapping) error {
	key := objectKey(&want)
	var got operatorv1alpha1.DPUHostMapping
	if err := r.Get(ctx, key, &got); err != nil {
		if apierrors.IsNotFound(err) {
			return r.createMapping(ctx, want)
		}
		return err
	}
	return r.updateMapping(ctx, &got, want)
}

// deleteMappingUnconditionally removes a mapping even when its immutable spec
// names a different device. Disabled mode uses it because no mapping should
// remain, including a conflicting object that enabled mode deliberately leaves
// alone.
func (r *Reconciler) deleteMappingUnconditionally(ctx context.Context, key types.NamespacedName) error {
	var obj operatorv1alpha1.DPUHostMapping
	if err := r.Get(ctx, key, &obj); err != nil {
		return client.IgnoreNotFound(err)
	}
	return client.IgnoreNotFound(r.Delete(ctx, &obj, client.Preconditions{UID: &obj.UID}))
}

func (r *Reconciler) deleteMapping(ctx context.Context, key types.NamespacedName) error {
	var obj operatorv1alpha1.DPUHostMapping
	if err := r.Get(ctx, key, &obj); err != nil {
		return client.IgnoreNotFound(err)
	}
	// A same-name object with a different immutable device identity is not
	// ours to delete while that device still exists. Leave it for the device
	// it names; the orphan path below still removes it if that device is gone.
	if obj.Spec.DPUDeviceName != "" && obj.Spec.DPUDeviceName != key.Name {
		var device provisioningv1alpha1.DPUDevice
		err := r.reader().Get(ctx, types.NamespacedName{
			Namespace: key.Namespace, Name: obj.Spec.DPUDeviceName,
		}, &device)
		if err == nil {
			return nil
		}
		if !apierrors.IsNotFound(err) {
			return err
		}
	}
	return client.IgnoreNotFound(r.Delete(ctx, &obj, client.Preconditions{UID: &obj.UID}))
}

// deleteMappingsForDevice removes mappings whose immutable spec names a
// DPUDevice that no longer exists, even when the mapping's metadata.name is
// different. This is the orphan path for a conflicting same-name object.
func (r *Reconciler) deleteMappingsForDevice(ctx context.Context, key types.NamespacedName) error {
	mappings := &operatorv1alpha1.DPUHostMappingList{}
	if err := r.List(ctx, mappings, client.InNamespace(key.Namespace),
		client.MatchingFields{mappingDeviceIndexField: key.Name}); err != nil {
		return err
	}
	errs := make([]error, 0, len(mappings.Items))
	for i := range mappings.Items {
		obj := &mappings.Items[i]
		if obj.Name == key.Name || obj.Spec.DPUDeviceName != key.Name {
			continue
		}
		errs = append(errs, client.IgnoreNotFound(
			r.Delete(ctx, obj, client.Preconditions{UID: &obj.UID}),
		))
	}
	return errors.Join(errs...)
}

func (r *Reconciler) nodesForDevice(ctx context.Context, key client.ObjectKey) ([]provisioningv1alpha1.DPUNode, error) {
	var list provisioningv1alpha1.DPUNodeList
	err := r.List(ctx, &list, client.InNamespace(key.Namespace), client.MatchingFields{dpuNodeByDeviceIndexField: key.Name})
	return list.Items, err
}

func (r *Reconciler) currentDPUForDevice(ctx context.Context, device *provisioningv1alpha1.DPUDevice) (*provisioningv1alpha1.DPU, error) {
	var list provisioningv1alpha1.DPUList
	if err := r.List(ctx, &list,
		client.InNamespace(device.Namespace),
		client.MatchingFields{dpuByDeviceIndexField: device.Name},
	); err != nil {
		return nil, err
	}
	return selectCurrentDPU(list.Items), nil
}

func selectCurrentDPU(dpus []provisioningv1alpha1.DPU) *provisioningv1alpha1.DPU {
	var selected *provisioningv1alpha1.DPU
	for i := range dpus {
		candidate := &dpus[i]
		if selected == nil || preferDPU(candidate, selected) {
			selected = candidate
		}
	}
	return selected
}

func (r *Reconciler) holdForDevice(
	ctx context.Context,
	device *provisioningv1alpha1.DPUDevice,
	nodes []provisioningv1alpha1.DPUNode,
) (*provisioningv1alpha1.DPUNodeMaintenance, error) {
	if len(nodes) != 1 {
		return nil, nil
	}
	node := &nodes[0]
	var maintenance provisioningv1alpha1.DPUNodeMaintenance
	key := types.NamespacedName{
		Namespace: device.Namespace,
		Name:      HoldMaintenanceName(node.Name),
	}
	if err := r.Get(ctx, key, &maintenance); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	if maintenance.Spec.DPUNodeName != node.Name {
		return nil, nil
	}
	return &maintenance, nil
}

func dpuNodeByDeviceIndex(obj client.Object) []string {
	node := obj.(*provisioningv1alpha1.DPUNode)
	names := make([]string, 0, len(node.Spec.DPUs))
	for _, d := range node.Spec.DPUs {
		names = append(names, d.Name)
	}
	return names
}

func dpuByDeviceIndex(obj client.Object) []string {
	return []string{obj.(*provisioningv1alpha1.DPU).Spec.DPUDeviceName}
}

func agentBMHIndex(obj client.Object) []string {
	if name := obj.GetLabels()[agentBMHLabel]; name != "" && obj.GetDeletionTimestamp().IsZero() {
		return []string{name}
	}
	return nil
}

// Agents can live in a shared hardware namespace. CAPI infrastructure
// references, in contrast, are always local to the Machine namespace.
func agentMachineKey(o *unstructured.Unstructured) client.ObjectKey {
	var ns, name string
	switch o.GroupVersionKind() {
	case agentGVK:
		ns, name = o.GetAnnotations()[agentMachineRefNamespaceAnnotation], o.GetLabels()[agentMachineRefLabel]
	case machineGVK:
		field := func(key string) string { return nestedString(o.Object, "spec", "infrastructureRef", key) }
		gv, err := schema.ParseGroupVersion(field("apiVersion"))
		if err != nil || gv.Group != agentMachineGK.Group || gv.Version == "" || field("kind") != agentMachineGK.Kind {
			return client.ObjectKey{}
		}
		ns, name = o.GetNamespace(), field("name")
		if refNS := field("namespace"); refNS != "" && refNS != ns {
			return client.ObjectKey{}
		}
	}
	if ns == "" || name == "" {
		return client.ObjectKey{}
	}
	return client.ObjectKey{Namespace: ns, Name: name}
}

func agentMachineIndex(o client.Object) []string {
	if key := agentMachineKey(o.(*unstructured.Unstructured)); key.Name != "" && o.GetDeletionTimestamp().IsZero() {
		return []string{key.String()}
	}
	return nil
}

func (r *Reconciler) agentsForAgentMachine(ctx context.Context, key client.ObjectKey) ([]unstructured.Unstructured, error) {
	agents := newUnstructuredList(agentGVK)
	err := r.List(ctx, agents, client.MatchingFields{agentMachineIndexField: key.String()})
	return agents.Items, err
}

func mappingDeviceIndex(obj client.Object) []string {
	name := obj.(*operatorv1alpha1.DPUHostMapping).Spec.DPUDeviceName
	if name == "" {
		return nil
	}
	return []string{name}
}

// The index only routes events. Resolution reads the current source objects.
func mappingRoutingKeys(obj client.Object) []string {
	m := obj.(*operatorv1alpha1.DPUHostMapping)
	status := &m.Status
	var keys []string
	if status.DPUNodeName != "" {
		keys = append(keys, nodeRoutingKey(m.Namespace, status.DPUNodeName))
	}
	if status.Serial != "" {
		keys = append(keys, nicRoutingKey(status.Serial))
	}
	if b := status.BareMetalHostRef; b != nil {
		keys = append(keys, hostRoutingKey(b.Namespace, b.Name))
	}
	return keys
}

func nodeRoutingKey(namespace, name string) string {
	return "node/" + namespace + "/" + name
}

func nicRoutingKey(serial string) string {
	return "nic/" + NormalizeSerial(serial)
}

func hostRoutingKey(namespace, name string) string {
	return "host/" + namespace + "/" + name
}

func (r *Reconciler) requestsForObject(ctx context.Context, obj client.Object) []reconcile.Request {
	keys := sets.New[client.ObjectKey]()
	if err := r.route(ctx, obj, keys); err != nil {
		// Map functions cannot return errors. Repair a missed cache lookup via
		// the retryable full pass, never by silently dropping a change.
		log.FromContext(ctx).Error(err, "Routing mapping update", "object", objectKey(obj))
		keys.Insert(syncAllKey)
	}
	out := make([]reconcile.Request, 0, len(keys))
	for key := range keys {
		out = append(out, reconcile.Request{NamespacedName: key})
	}
	return out
}

// controller-runtime calls route for both sides of an update. Hardware
// changes can also invalidate other cards on the same node.
func (r *Reconciler) route(ctx context.Context, obj client.Object, keys sets.Set[client.ObjectKey]) error {
	var routingKeys []string
	var serials []string
	includeSiblings := false
	switch o := obj.(type) {
	case *operatorv1alpha1.DPUHostMapping:
		keys.Insert(objectKey(o))
		if o.Status.DPUNodeName != "" {
			routingKeys = append(routingKeys, nodeRoutingKey(o.Namespace, o.Status.DPUNodeName))
		}
	case *operatorv1alpha1.DPFHCPProvisionerConfig:
		keys.Insert(syncAllKey)
	case *provisioningv1alpha1.DPUDevice:
		keys.Insert(objectKey(o))
		includeSiblings = true
	case *provisioningv1alpha1.DPU:
		if name := o.Spec.DPUDeviceName; name != "" {
			keys.Insert(client.ObjectKey{Namespace: o.Namespace, Name: name})
		}
	case *provisioningv1alpha1.DPUNode:
		addNodeDevices(keys, o)
	case *provisioningv1alpha1.DPUNodeMaintenance:
		if o.Name == HoldMaintenanceName(o.Spec.DPUNodeName) {
			routingKeys = append(routingKeys, nodeRoutingKey(o.Namespace, o.Spec.DPUNodeName))
		}
	case *bmov1alpha1.BareMetalHost:
		if ns, name, present := DPUNodeClaim(o.Annotations); present {
			routingKeys = append(routingKeys, nodeRoutingKey(ns, name))
		} else {
			var hfc bmov1alpha1.HostFirmwareComponents
			if err := r.Get(ctx, objectKey(o), &hfc); err != nil {
				return client.IgnoreNotFound(err)
			}
			serials = hfcNICSerialIndex(&hfc)
		}
	case *bmov1alpha1.HostFirmwareComponents:
		serials = hfcNICSerialIndex(o)
	case *unstructured.Unstructured:
		// Always include the event's own host, even after a delete or
		// relabel. Peers sharing the reference can enter or leave ambiguity.
		if o.GroupVersionKind() == agentGVK {
			routingKeys = append(routingKeys, agentBMHRoutingKey(o))
		}
		if ref := agentMachineKey(o); ref.Name != "" {
			agents, err := r.agentsForAgentMachine(ctx, ref)
			if err != nil {
				return err
			}
			for i := range agents {
				if o.GroupVersionKind() != agentGVK || objectKey(&agents[i]) != objectKey(o) {
					routingKeys = append(routingKeys, agentBMHRoutingKey(&agents[i]))
				}
			}
		}
	}
	for _, serial := range serials {
		routingKeys = append(routingKeys, nicRoutingKey(serial))
	}
	for _, routingKey := range routingKeys {
		var mappings operatorv1alpha1.DPUHostMappingList
		if err := r.List(ctx, &mappings, client.MatchingFields{mappingRoutingIndexField: routingKey}); err != nil {
			return err
		}
		for i := range mappings.Items {
			keys.Insert(objectKey(&mappings.Items[i]))
		}
	}
	if includeSiblings || len(serials) > 0 {
		for _, key := range keys.UnsortedList() {
			nodes, err := r.nodesForDevice(ctx, key)
			if err != nil {
				return err
			}
			for i := range nodes {
				addNodeDevices(keys, &nodes[i])
			}
		}
	}
	return nil
}

func addNodeDevices(keys sets.Set[client.ObjectKey], node *provisioningv1alpha1.DPUNode) {
	for _, d := range node.Spec.DPUs {
		keys.Insert(client.ObjectKey{Namespace: node.Namespace, Name: d.Name})
	}
}

func agentBMHRoutingKey(agent client.Object) string {
	return hostRoutingKey(agent.GetNamespace(), agent.GetLabels()[agentBMHLabel])
}

func (r *Reconciler) siblingConflict(
	ctx context.Context,
	device *provisioningv1alpha1.DPUDevice,
	node *provisioningv1alpha1.DPUNode,
	own *bmov1alpha1.BareMetalHost,
) (bool, error) {
	ownKey := objectKey(own)
	for _, ref := range node.Spec.DPUs {
		if ref.Name == device.Name {
			continue
		}
		var sibling provisioningv1alpha1.DPUDevice
		key := types.NamespacedName{Namespace: node.Namespace, Name: ref.Name}
		if err := r.Get(ctx, key, &sibling); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return false, err
		}
		siblingNodes, err := r.nodesForDevice(ctx, key)
		if err != nil {
			return false, err
		}
		if len(siblingNodes) != 1 || siblingNodes[0].Name != node.Name {
			continue
		}
		bmh, reason, _, err := r.bmhForFirmwareSerial(ctx, &sibling, observedSerial(&sibling))
		if err != nil {
			return false, err
		}
		// An unmatched sibling has no evidence. An ambiguous one has
		// evidence of another host even though no BMH was selected.
		if reason == ReasonAmbiguous || (bmh != nil && objectKey(bmh) != ownKey) {
			return true, nil
		}
	}
	return false, nil
}

func (r *Reconciler) resolveBMH(
	ctx context.Context,
	device *provisioningv1alpha1.DPUDevice,
	serial string,
	nodes []provisioningv1alpha1.DPUNode,
) (*bmov1alpha1.BareMetalHost, string, string, error) {
	if len(nodes) > 1 {
		return nil, ReasonAmbiguous, fmt.Sprintf("%d DPUNodes list this card", len(nodes)), nil
	}
	if len(nodes) == 0 {
		return r.bmhForFirmwareSerial(ctx, device, serial)
	}
	// An explicit claim covers the entire node. Only firmware matches can
	// disagree across siblings.
	node := &nodes[0]
	var claims bmov1alpha1.BareMetalHostList
	if err := r.List(ctx, &claims, client.MatchingFields{bmhDPUNodeIndexField: objectKey(node).String()}); err != nil {
		return nil, "", "", err
	}
	var host *bmov1alpha1.BareMetalHost
	for i := range claims.Items {
		if !claims.Items[i].DeletionTimestamp.IsZero() {
			continue
		}
		if host != nil {
			return nil, ReasonAmbiguous, fmt.Sprintf("more than one BareMetalHost explicitly names DPUNode %s", node.Name), nil
		}
		host = &claims.Items[i]
	}
	if host != nil {
		return host, "", "", nil
	}
	host, reason, detail, err := r.bmhForFirmwareSerial(ctx, device, serial)
	if err != nil || host == nil {
		return host, reason, detail, err
	}
	conflict, err := r.siblingConflict(ctx, device, node, host)
	if conflict {
		return nil, ReasonAmbiguous, fmt.Sprintf("cards on DPUNode %s resolve to different BareMetalHosts", node.Name), nil
	}
	return host, "", "", err
}

func (r *Reconciler) bmhForFirmwareSerial(ctx context.Context, device *provisioningv1alpha1.DPUDevice, serial string) (*bmov1alpha1.BareMetalHost, string, string, error) {
	if serial == "" || !meta.IsStatusConditionTrue(device.Status.Conditions, string(provisioningv1alpha1.ConditionDpuDeviceReady)) {
		return nil, ReasonUnmapped, "waiting for the DPUDevice to be Ready with an observed serial", nil
	}
	var hfcs bmov1alpha1.HostFirmwareComponentsList
	if err := r.List(ctx, &hfcs, client.MatchingFields{hfcNICSerialIndexField: serial}); err != nil {
		return nil, "", "", err
	}
	// The serial index is built from status.components, so every inventory
	// listed here already contains an exact match; the components are not
	// rescanned.
	var match *bmov1alpha1.BareMetalHost
	for i := range hfcs.Items {
		hfc := &hfcs.Items[i]
		if !hfc.DeletionTimestamp.IsZero() {
			continue
		}
		bmh := &bmov1alpha1.BareMetalHost{}
		if err := r.Get(ctx, types.NamespacedName{Namespace: hfc.Namespace, Name: hfc.Name}, bmh); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return nil, "", "", err
		}
		if !bmh.DeletionTimestamp.IsZero() || !hfcOwnedByBMH(hfc, bmh) {
			continue
		}
		if _, _, present := DPUNodeClaim(bmh.Annotations); present {
			continue
		}
		if match != nil {
			return nil, ReasonAmbiguous, "more than one BareMetalHost firmware inventory lists this serial", nil
		}
		match = bmh
	}
	if match == nil {
		return nil, ReasonUnmapped, "no BareMetalHost firmware inventory lists this serial", nil
	}
	return match, "", "", nil
}
