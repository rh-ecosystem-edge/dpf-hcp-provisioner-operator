package dpuhostmapping

import (
	"context"
	"errors"
	"fmt"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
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
	dpunodeByDeviceIndexField = "dpuhostmapping-dpunode-device"
	dpuByDeviceIndexField     = "dpuhostmapping-dpu-device"
	mappingLinkIndexField     = "dpuhostmapping-link"
	agentBMHIndexField        = "dpuhostmapping-agent-bmh"
	infrastructureIndexField  = "dpuhostmapping-infrastructure"
)

// Config changes and cache errors use this full pass. Use per-row deletes
// so disabling works with the operator's existing RBAC.
func (r *Reconciler) syncAll(ctx context.Context, enabled bool) error {
	var mappings operatorv1alpha1.DPUHostMappingList
	if err := r.List(ctx, &mappings); err != nil {
		return err
	}
	if !enabled {
		// The rows are already in hand; delete each one instead of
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
		keys.Insert(objectRef(&mappings.Items[i]))
	}
	for i := range devices.Items {
		keys.Insert(objectRef(&devices.Items[i]))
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
			return r.deleteMapping(ctx, key)
		}
		return err
	}
	obj, err := r.resolveDevice(ctx, &device)
	if err != nil {
		return err
	}
	return r.syncMapping(ctx, obj)
}

func (r *Reconciler) resolveDevice(ctx context.Context, device *provisioningv1alpha1.DPUDevice) (operatorv1alpha1.DPUHostMapping, error) {
	var obj operatorv1alpha1.DPUHostMapping
	nodes, err := r.nodesForDevice(ctx, objectRef(device))
	if err != nil {
		return obj, err
	}
	dpu, err := r.installationForDevice(ctx, device)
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
	want.Labels = mappingLabels(&want)
	key := objectRef(&want)
	var got operatorv1alpha1.DPUHostMapping
	if err := r.Get(ctx, key, &got); err != nil {
		if apierrors.IsNotFound(err) {
			return r.createMapping(ctx, want)
		}
		return err
	}
	return r.updateMapping(ctx, &got, want)
}

func (r *Reconciler) deleteMapping(ctx context.Context, key types.NamespacedName) error {
	var obj operatorv1alpha1.DPUHostMapping
	if err := r.Get(ctx, key, &obj); err != nil {
		return client.IgnoreNotFound(err)
	}
	return client.IgnoreNotFound(r.Delete(ctx, &obj, client.Preconditions{UID: &obj.UID}))
}

func (r *Reconciler) nodesForDevice(ctx context.Context, key client.ObjectKey) ([]provisioningv1alpha1.DPUNode, error) {
	var list provisioningv1alpha1.DPUNodeList
	err := r.List(ctx, &list, client.InNamespace(key.Namespace), client.MatchingFields{dpunodeByDeviceIndexField: key.Name})
	return list.Items, err
}

func (r *Reconciler) installationForDevice(ctx context.Context, device *provisioningv1alpha1.DPUDevice) (*provisioningv1alpha1.DPU, error) {
	var list provisioningv1alpha1.DPUList
	if err := r.List(ctx, &list,
		client.InNamespace(device.Namespace),
		client.MatchingFields{dpuByDeviceIndexField: device.Name},
	); err != nil {
		return nil, err
	}
	return selectInstallation(list.Items), nil
}

func selectInstallation(dpus []provisioningv1alpha1.DPU) *provisioningv1alpha1.DPU {
	var selected *provisioningv1alpha1.DPU
	for i := range dpus {
		candidate := &dpus[i]
		if selected == nil || preferInstallation(candidate, selected) {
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

func dpunodeByDeviceIndex(obj client.Object) []string {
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
func infrastructureKey(o *unstructured.Unstructured) client.ObjectKey {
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

func infrastructureIndex(o client.Object) []string {
	if key := infrastructureKey(o.(*unstructured.Unstructured)); key.Name != "" && o.GetDeletionTimestamp().IsZero() {
		return []string{key.String()}
	}
	return nil
}

func (r *Reconciler) agentsForInfrastructure(ctx context.Context, key client.ObjectKey) ([]unstructured.Unstructured, error) {
	agents := newUnstructuredList(agentGVK)
	err := r.List(ctx, agents, client.MatchingFields{infrastructureIndexField: key.String()})
	return agents.Items, err
}

// The index only routes events. Resolution reads the current source objects.
func mappingLinks(obj client.Object) []string {
	m := obj.(*operatorv1alpha1.DPUHostMapping)
	s := &m.Status
	var links []string
	if s.DPUNodeName != "" {
		links = append(links, "node/"+m.Namespace+"/"+s.DPUNodeName)
	}
	if s.Serial != "" {
		links = append(links, "nic/"+hostmapping.NormalizeSerial(s.Serial))
	}
	if b := s.BareMetalHostRef; b != nil {
		links = append(links, "host/"+b.Namespace+"/"+b.Name)
	}
	return links
}

func (r *Reconciler) requestsForObject(ctx context.Context, obj client.Object) []reconcile.Request {
	keys := sets.New[client.ObjectKey]()
	if err := r.route(ctx, obj, keys); err != nil {
		// Map functions cannot return errors. Repair a missed cache lookup via
		// the retryable full pass, never by silently dropping a change.
		log.FromContext(ctx).Error(err, "Routing mapping update", "object", objectRef(obj))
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
	var links []string
	var serials []string
	includeSiblings := false
	switch o := obj.(type) {
	case *operatorv1alpha1.DPUHostMapping:
		keys.Insert(objectRef(o))
		if o.Status.DPUNodeName != "" {
			links = append(links, "node/"+o.Namespace+"/"+o.Status.DPUNodeName)
		}
	case *operatorv1alpha1.DPFHCPProvisionerConfig:
		keys.Insert(syncAllKey)
	case *provisioningv1alpha1.DPUDevice:
		keys.Insert(objectRef(o))
		includeSiblings = true
	case *provisioningv1alpha1.DPU:
		if name := o.Spec.DPUDeviceName; name != "" {
			keys.Insert(client.ObjectKey{Namespace: o.Namespace, Name: name})
		}
	case *provisioningv1alpha1.DPUNode:
		addNodeDevices(keys, o)
	case *provisioningv1alpha1.DPUNodeMaintenance:
		if o.Name == HoldMaintenanceName(o.Spec.DPUNodeName) {
			links = append(links, "node/"+o.Namespace+"/"+o.Spec.DPUNodeName)
		}
	case *bmov1alpha1.BareMetalHost:
		if ns, name, present := hostmapping.DPUNodeClaim(o.Annotations); present {
			links = append(links, "node/"+ns+"/"+name)
		} else {
			var hfc bmov1alpha1.HostFirmwareComponents
			if err := r.Get(ctx, objectRef(o), &hfc); err != nil {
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
			links = append(links, agentHostLink(o))
		}
		if ref := infrastructureKey(o); ref.Name != "" {
			agents, err := r.agentsForInfrastructure(ctx, ref)
			if err != nil {
				return err
			}
			for i := range agents {
				if o.GroupVersionKind() != agentGVK || objectRef(&agents[i]) != objectRef(o) {
					links = append(links, agentHostLink(&agents[i]))
				}
			}
		}
	}
	for _, serial := range serials {
		links = append(links, "nic/"+serial)
	}
	for _, link := range links {
		var rows operatorv1alpha1.DPUHostMappingList
		if err := r.List(ctx, &rows, client.MatchingFields{mappingLinkIndexField: link}); err != nil {
			return err
		}
		for i := range rows.Items {
			keys.Insert(objectRef(&rows.Items[i]))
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

func agentHostLink(agent client.Object) string {
	return "host/" + agent.GetNamespace() + "/" + agent.GetLabels()[agentBMHLabel]
}

func (r *Reconciler) siblingConflict(
	ctx context.Context,
	device *provisioningv1alpha1.DPUDevice,
	node *provisioningv1alpha1.DPUNode,
	own *bmov1alpha1.BareMetalHost,
) (bool, error) {
	ownKey := objectRef(own)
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
		bmh, reason, _, err := r.firmwareHost(ctx, &sibling, observedSerial(&sibling))
		if err != nil {
			return false, err
		}
		// An unmatched sibling has no evidence. An ambiguous one has
		// evidence of another host even though no BMH was selected.
		if reason == ReasonAmbiguous || (bmh != nil && objectRef(bmh) != ownKey) {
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
		return r.firmwareHost(ctx, device, serial)
	}
	// An explicit claim covers the entire node. Only firmware matches can
	// disagree across siblings.
	node := &nodes[0]
	var claims bmov1alpha1.BareMetalHostList
	if err := r.List(ctx, &claims, client.MatchingFields{bmhDPUNodeIndexField: objectRef(node).String()}); err != nil {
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
	host, reason, detail, err := r.firmwareHost(ctx, device, serial)
	if err != nil || host == nil {
		return host, reason, detail, err
	}
	conflict, err := r.siblingConflict(ctx, device, node, host)
	if conflict {
		return nil, ReasonAmbiguous, fmt.Sprintf("cards on DPUNode %s resolve to different BareMetalHosts", node.Name), nil
	}
	return host, "", "", err
}

func (r *Reconciler) firmwareHost(ctx context.Context, device *provisioningv1alpha1.DPUDevice, serial string) (*bmov1alpha1.BareMetalHost, string, string, error) {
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
		if _, _, present := hostmapping.DPUNodeClaim(bmh.Annotations); present {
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
