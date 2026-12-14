/*
Copyright 2025.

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

package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"github.com/openmcp-project/controller-utils/pkg/clusters"
	"github.com/openmcp-project/controller-utils/pkg/conditions"
	ctrlutils "github.com/openmcp-project/controller-utils/pkg/controller"
	"github.com/openmcp-project/controller-utils/pkg/controller/smartrequeue"
	errutils "github.com/openmcp-project/controller-utils/pkg/errors"
	"github.com/openmcp-project/extensibility-utils/pkg/discovery"
	openmcpconsts "github.com/openmcp-project/openmcp-operator/api/constants"
	corev1 "k8s.io/api/core/v1"
	rbac "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/source"

	"github.com/openmcp-project/control-plane-operator/api/v1beta1"
	"github.com/openmcp-project/controller-utils/pkg/image"
	clustersv1alpha1 "github.com/openmcp-project/openmcp-operator/api/clusters/v1alpha1"
	commonapi "github.com/openmcp-project/openmcp-operator/api/common"
	providersv1alpha1 "github.com/openmcp-project/openmcp-operator/api/provider/v1alpha1"
	"github.com/openmcp-project/openmcp-operator/lib/clusteraccess"
	libutils "github.com/openmcp-project/openmcp-operator/lib/utils"

	v1alpha1 "github.com/openmcp-project/service-provider-crossplane/api/v1alpha1"
	"github.com/openmcp-project/service-provider-crossplane/internal/scheme"
	"github.com/openmcp-project/service-provider-crossplane/pkg/component"
	"github.com/openmcp-project/service-provider-crossplane/pkg/crossplane"
	sputils "github.com/openmcp-project/service-provider-crossplane/pkg/utils"

	crossplanev1beta1 "github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/openmcp-project/control-plane-operator/pkg/controlplane/components"
	"github.com/openmcp-project/control-plane-operator/pkg/juggler"
	"github.com/openmcp-project/control-plane-operator/pkg/juggler/fluxcd"
	"github.com/openmcp-project/control-plane-operator/pkg/juggler/object"
	"github.com/openmcp-project/control-plane-operator/pkg/utils/rcontext"
)

var (
	errComponentRemaining = errors.New("at least one component is still installed")

	// FinalizerLegacy is the legacy finalizer for Crossplane instance resources.
	FinalizerLegacy = providersv1alpha1.GroupVersion.Group + "/finalizers"
	// FinalizerComponents is the finalizer for resources managed by the Juggler.
	FinalizerComponents = v1alpha1.GroupVersion.Group + "/components"
	// FinalizerAccess is the finalizer for access requests.
	FinalizerAccess = v1alpha1.GroupVersion.Group + "/mcp-access"

	// controllerName = v1alpha1.GroupVersion.Group
	// TODO: In order to avoid issues during the api group change with existing instances,
	// the name of the cluster access reconciler needs to stay the same.
	// This should be changed when there will be a solution for this.
	clusterAccessReconcilerName = "crossplane.services.openmcp.cloud"
)

const (
	requestSuffixMCP = "--mcp"
	secretNamePrefix = "sp-crossplane-"
	resourceLabel    = "crossplane.services.open-control-plane.io/resource"
)

// CrossplaneReconciler reconciles a Crossplane object
type CrossplaneReconciler struct {
	PlatformCluster         *clusters.Cluster
	OnboardingCluster       *clusters.Cluster
	ClusterAccessReconciler clusteraccess.Reconciler
	Recorder                events.EventRecorder
	RequeueStore            *smartrequeue.Store
	RecieveEventsChannel    <-chan event.GenericEvent
	ProviderNamespace       string
	ProviderName            string
}

// Reconcile reconciles the Crossplane instance.
// +kubebuilder:rbac:groups=crossplane.services.openmcp.cloud,resources=crossplanes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=crossplane.services.openmcp.cloud,resources=crossplanes/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=crossplane.services.openmcp.cloud,resources=crossplanes/finalizers,verbs=update
func (r *CrossplaneReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := log.FromContext(ctx)

	xp := &v1alpha1.Crossplane{}
	if err := r.OnboardingCluster.Client().Get(ctx, req.NamespacedName, xp); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	oldXP := xp.DeepCopy()

	log.Info("Reconciling Crossplane")

	rr := ctrlutils.ReconcileResult[*v1alpha1.Crossplane]{
		Object:    xp,
		OldObject: oldXP,
	}

	skip, err := r.handleOperationAnnotation(ctx, xp)
	if err != nil {
		return ctrl.Result{}, err
	}
	if skip {
		ctrlutils.GenerateCreateConditionFunc(&rr)(ConditionTypeReconciled, metav1.ConditionFalse, ReasonReconciliationIgnored, fmt.Sprintf("Reconciliation of %s/%s skipped due to ignore operation annotation", xp.Namespace, xp.Name))
		rr.SmartRequeue = ctrlutils.SR_NO_REQUEUE
		return r.updateStatus(ctx, rr)
	}

	r.doReconcile(ctx, req, &rr)

	return r.updateStatus(ctx, rr)
}

func (r *CrossplaneReconciler) updateStatus(ctx context.Context, rr ctrlutils.ReconcileResult[*v1alpha1.Crossplane]) (ctrl.Result, error) {
	return ctrlutils.NewOpenMCPStatusUpdaterBuilder[*v1alpha1.Crossplane]().
		WithNestedStruct("Status").
		WithConditionUpdater(false).
		WithConditionEvents(r.Recorder, conditions.EventPerChange).
		WithPhaseUpdateFunc(computePhase).
		WithSmartRequeue(r.RequeueStore, smartRequeueConditional).
		Build().
		UpdateStatus(ctx, r.OnboardingCluster.Client(), rr)
}

func (r *CrossplaneReconciler) handleOperationAnnotation(ctx context.Context, xp *v1alpha1.Crossplane) (bool, error) {
	log := log.FromContext(ctx)

	if ctrlutils.HasAnnotationWithValue(xp, openmcpconsts.OperationAnnotation, openmcpconsts.OperationAnnotationValueIgnore) {
		log.Info("Ignoring resource due to ignore operation annotation")
		return true, nil
	}

	if ctrlutils.HasAnnotationWithValue(xp, openmcpconsts.OperationAnnotation, openmcpconsts.OperationAnnotationValueReconcile) {
		log.Info("Reconciliation requested via operation annotation. Removing annotation and proceeding with reconciliation")
		if err := ctrlutils.EnsureAnnotation(ctx, r.OnboardingCluster.Client(), xp, openmcpconsts.OperationAnnotation, openmcpconsts.OperationAnnotationValueReconcile, true, ctrlutils.DELETE); err != nil {
			return false, fmt.Errorf("failed to remove reconcile operation annotation: %w", err)
		}
	}

	return false, nil
}

func inDeletion(obj client.Object) bool {
	return !obj.GetDeletionTimestamp().IsZero()
}

// readyForCleanup checks if the Crossplane instance is in deletion and components have already been cleaned up successfully.
func (r *CrossplaneReconciler) readyForCleanup(crossplane *v1alpha1.Crossplane) bool {
	return inDeletion(crossplane) &&
		!r.hasFinalizer(crossplane, FinalizerComponents) &&
		!r.hasFinalizer(crossplane, FinalizerLegacy)
}

func (r *CrossplaneReconciler) doReconcile(ctx context.Context, req ctrl.Request, rr *ctrlutils.ReconcileResult[*v1alpha1.Crossplane]) {
	xp := rr.Object
	addCondition := ctrlutils.GenerateCreateConditionFunc(rr)

	// Get ProviderConfig from Platform cluster
	pc := &v1alpha1.ProviderConfig{}
	if err := r.PlatformCluster.Client().Get(ctx, types.NamespacedName{Name: r.ProviderName}, pc); err != nil {
		addCondition(ConditionTypeReconciled, metav1.ConditionFalse, ReasonProviderConfigNotFound, fmt.Sprintf("ProviderConfig '%s' not found: %v", r.ProviderName, err))
		rr.ReconcileError = errutils.WithReason(err, ReasonProviderConfigNotFound)
		r.Recorder.Eventf(xp, nil, corev1.EventTypeWarning, ReasonProviderConfigNotFound, "Reconcile", "ProviderConfig '%s' not found: %v", r.ProviderName, err)
		return
	}
	resolver, err := sputils.NewResolver(pc, r.PlatformCluster, r.ProviderName, r.ProviderNamespace)
	if err != nil {
		addCondition(ConditionTypeReconciled, metav1.ConditionFalse, ReasonResolverCreationFailed, fmt.Sprintf("Failed to create resolver: %v", err))
		rr.ReconcileError = errutils.WithReason(err, ReasonResolverCreationFailed)
		r.Recorder.Eventf(xp, nil, corev1.EventTypeWarning, ReasonResolverCreationFailed, "Reconcile", "Failed to create resolver: %v", err)
		return
	}

	// Setup reconciliation context
	ctx, err = r.setupReconciliationContext(ctx, req, resolver, pc)
	if err != nil {
		addCondition(ConditionTypeReconciled, metav1.ConditionFalse, ReasonReconciliationContextFailed, err.Error())
		rr.ReconcileError = errutils.WithReason(err, ReasonReconciliationContextFailed)
		return
	}

	// Check if object is in deletion and everything except for the access request has been cleaned up already.
	if r.readyForCleanup(xp) {
		addCondition(ConditionTypeReconciled, metav1.ConditionFalse, ReasonDeletionInProgress, "Cleaning up cluster access")
		rr.SmartRequeue = ctrlutils.SR_RESET
		r.doCleanupClusterAccess(ctx, req, xp, rr)
		return
	}

	// Setup cluster access
	mcpCluster, mcpAccessRequest, result, err := r.setupClusterAccess(ctx, req, xp)
	if err != nil {
		addCondition(ConditionTypeReconciled, metav1.ConditionFalse, ReasonClusterAccessFailed, err.Error())
		rr.ReconcileError = errutils.WithReason(err, ReasonClusterAccessFailed)
		r.Recorder.Eventf(xp, nil, corev1.EventTypeWarning, ReasonClusterAccessFailed, "Reconcile", "Cluster access setup failed: %v", err)
		return
	}
	if result != nil {
		addCondition(ConditionTypeReconciled, metav1.ConditionFalse, ReasonClusterAccessPending, "Cluster access request pending")
		rr.SmartRequeue = ctrlutils.SR_BACKOFF
		rr.Result = *result
		return
	}

	// Setup Flux kubeconfig
	ctx = r.setupFluxKubeconfig(ctx, mcpAccessRequest)

	// Pre-reconciliation steps succeeded
	addCondition(ConditionTypeReconciled, metav1.ConditionTrue, ReasonReconciled, "")

	// Reconcile components
	r.doReconcileComponents(ctx, mcpCluster.Client(), xp, pc, resolver, rr)
}

//nolint:gocyclo
func (r *CrossplaneReconciler) doReconcileComponents(ctx context.Context, mcpClient client.Client, xp *v1alpha1.Crossplane, pc *v1alpha1.ProviderConfig, resolver discovery.Resolver, rr *ctrlutils.ReconcileResult[*v1alpha1.Crossplane]) {
	if inDeletion(xp) {
		r.doDeleteComponents(ctx, mcpClient, xp, pc, resolver, rr)
		return
	}

	// Add components finalizer
	if err := r.ensureFinalizer(ctx, xp, FinalizerComponents); err != nil {
		rr.ReconcileError = errutils.WithReason(fmt.Errorf("failed to add components finalizer: %w", err), ReasonFinalizerFailed)
		return
	}
	// Remove legacy finalizer
	if err := r.removeFinalizer(ctx, xp, FinalizerLegacy); err != nil {
		rr.ReconcileError = errutils.WithReason(fmt.Errorf("failed to remove legacy finalizer: %w", err), ReasonFinalizerFailed)
		return
	}

	credRef, err := resolver.Credentials(ctx)
	if err != nil {
		rr.ReconcileError = errutils.WithReason(fmt.Errorf("failed to fetch credentials: %w", err), ReasonComponentReconcileFailed)
		rr.Conditions = overrideCondition(rr.Conditions, ConditionTypeReconciled, metav1.ConditionFalse, ReasonComponentBuildFailed, err.Error())
		r.Recorder.Eventf(xp, nil, corev1.EventTypeWarning, ReasonComponentReconcileFailed, "Reconcile", "Failed to fetch credentials: %v", err)
		return
	}

	componentConditions, err := r.createOrUpdateCrossplaneInstance(ctx, credRef, mcpClient, xp, pc)
	if err != nil {
		rr.ReconcileError = errutils.WithReason(errutils.IgnoreInvalidUserInput(err), ReasonComponentReconcileFailed)
		rr.Conditions = overrideCondition(rr.Conditions, ConditionTypeReconciled, metav1.ConditionFalse, ReasonComponentBuildFailed, err.Error())
		r.Recorder.Eventf(xp, nil, corev1.EventTypeWarning, ReasonComponentReconcileFailed, "Reconcile", "Failed to reconcile components: %v", err)
		return
	}

	rr.Conditions = append(rr.Conditions, componentConditions...)

	allReady := true
	for _, c := range componentConditions {
		if c.Status != metav1.ConditionTrue {
			allReady = false
			break
		}
	}
	if !allReady {
		rr.Conditions = overrideCondition(rr.Conditions, ConditionTypeReconciled, metav1.ConditionFalse, ReasonComponentReconcileFailed, "Not all components are ready")
	}

	// always do a backoff to not overload the reconciler
	// most of the times the components will become ready on the lower end of the back off
	// this should mostly handle crossplane instances that will never become ready and be stuck
	// the trade off is that the status update is not as instantaneous
	rr.SmartRequeue = ctrlutils.SR_BACKOFF
}

func (r *CrossplaneReconciler) doDeleteComponents(ctx context.Context, mcpClient client.Client, xp *v1alpha1.Crossplane, pc *v1alpha1.ProviderConfig, resolver discovery.Resolver, rr *ctrlutils.ReconcileResult[*v1alpha1.Crossplane]) {
	log := log.FromContext(ctx)

	if !r.hasFinalizer(xp, FinalizerComponents) {
		rr.SmartRequeue = ctrlutils.SR_RESET
		return
	}

	componentConditions, err := r.deleteControlPlaneComponents(ctx, mcpClient, xp, pc, resolver)
	rr.Conditions = append(rr.Conditions, componentConditions...)

	if errors.Is(err, errComponentRemaining) {
		log.Info(err.Error())
		rr.Conditions = overrideCondition(rr.Conditions, ConditionTypeReconciled, metav1.ConditionFalse, ReasonDeletionInProgress, "Deleting components")
		rr.SmartRequeue = ctrlutils.SR_BACKOFF
		return
	}
	if err != nil {
		rr.ReconcileError = errutils.WithReason(err, ReasonDeletionComponentCleanupError)
		rr.Conditions = overrideCondition(rr.Conditions, ConditionTypeReconciled, metav1.ConditionFalse, ReasonDeletionComponentCleanupError, err.Error())
		r.Recorder.Eventf(xp, nil, corev1.EventTypeWarning, ReasonDeletionComponentCleanupError, "Delete", "Failed to delete components: %v", err)
		return
	}

	// Remove components finalizer
	if err := r.removeFinalizer(ctx, xp, FinalizerComponents); err != nil {
		rr.ReconcileError = errutils.WithReason(fmt.Errorf("failed to remove components finalizer: %w", err), ReasonFinalizerFailed)
		return
	}

	rr.SmartRequeue = ctrlutils.SR_RESET
}

func (r *CrossplaneReconciler) doCleanupClusterAccess(ctx context.Context, req ctrl.Request, xp *v1alpha1.Crossplane, rr *ctrlutils.ReconcileResult[*v1alpha1.Crossplane]) {
	log := log.FromContext(ctx)

	// Delete AccessRequest
	res, err := r.ClusterAccessReconciler.ReconcileDelete(ctx, req)
	if err != nil {
		log.Error(err, "failed to delete cluster access for crossplane instance")
		rr.ReconcileError = errutils.WithReason(err, ReasonClusterAccessFailed)
		return
	}

	// AccessRequest was marked for deletion but not gone yet
	if res.RequeueAfter > 0 {
		rr.Result = res
		return
	}

	// Remove access finalizer
	if err := r.removeFinalizer(ctx, xp, FinalizerAccess); err != nil {
		log.Error(err, "failed to remove access finalizer")
		rr.ReconcileError = errutils.WithReason(err, ReasonFinalizerFailed)
	}
}

func (r *CrossplaneReconciler) setupReconciliationContext(ctx context.Context, req ctrl.Request, resolver discovery.Resolver, providerConfig *v1alpha1.ProviderConfig) (context.Context, error) {
	resolverFn := r.GetResolverFunc(ctx, resolver, providerConfig.Spec.RepositoryOverride)
	ctx = rcontext.WithVersionResolver(ctx, resolverFn)

	// ensure namespace on platform cluster
	tenantNamespace, err := libutils.StableMCPNamespace(req.Name, req.Namespace)
	if err != nil {
		return ctx, fmt.Errorf("failed to determine stable namespace for Crossplane instance: %w", err)
	}
	ctx = rcontext.WithTenantNamespace(ctx, tenantNamespace)

	return ctx, nil
}

func (r *CrossplaneReconciler) setupClusterAccess(ctx context.Context, req ctrl.Request, crossplane *v1alpha1.Crossplane) (*clusters.Cluster, *clustersv1alpha1.AccessRequest, *ctrl.Result, error) {
	log := log.FromContext(ctx)

	// Add access finalizer
	if err := r.ensureFinalizer(ctx, crossplane, FinalizerAccess); err != nil {
		return nil, nil, nil, err
	}
	// Remove legacy finalizer
	if err := r.removeFinalizer(ctx, crossplane, FinalizerLegacy); err != nil {
		return nil, nil, nil, err
	}

	// Create ClusterRequest/AccessRequest
	res, err := r.ClusterAccessReconciler.Reconcile(ctx, req)
	if err != nil {
		log.Error(err, "failed to reconcile cluster access for crossplane instance")
		return nil, nil, nil, err
	}

	// AccessRequest was created but not yet granted
	if res.RequeueAfter > 0 {
		result := ctrl.Result{RequeueAfter: res.RequeueAfter}
		return nil, nil, &result, nil
	}

	// Get MCPCluster and AccessRequest for Crossplane instance
	mcpCluster, err := r.ClusterAccessReconciler.MCPCluster(ctx, req)
	if err != nil {
		log.Error(err, "failed to get MCP cluster for Crossplane instance")
		return nil, nil, nil, err
	}
	ar, err := r.ClusterAccessReconciler.MCPAccessRequest(ctx, req)
	if err != nil {
		log.Error(err, "failed to get MCP AccessRequest for Crossplane instance")
		return nil, nil, nil, err
	}

	return mcpCluster, ar, nil, nil
}

func (r *CrossplaneReconciler) setupFluxKubeconfig(ctx context.Context, mcpAccessRequest *clustersv1alpha1.AccessRequest) context.Context {
	secretRef := &corev1.SecretReference{
		Name:      mcpAccessRequest.Status.SecretRef.Name,
		Namespace: mcpAccessRequest.Namespace,
	}
	ctx = rcontext.WithFluxKubeconfigRef(ctx, secretRef)
	return ctx
}

//nolint:gocyclo
func (r *CrossplaneReconciler) deleteControlPlaneComponents(ctx context.Context, mcpClient client.Client, xp *v1alpha1.Crossplane, pc *v1alpha1.ProviderConfig, resolver discovery.Resolver) ([]metav1.Condition, error) {
	// Use a tolerant version resolver during deletion: if a version is unknown,
	// return a placeholder so that components can still build their resource objects
	// (the Juggler identifies resources by name, not by URL content).
	ctx = rcontext.WithVersionResolver(ctx, tolerantResolverFunc(r.GetResolverFunc(ctx, resolver, pc.Spec.RepositoryOverride)))

	// Phase 1: Delete providers and functions while Crossplane is still running.
	// Crossplane must be running to process Provider/Function finalizers; its PreUninstall
	// hook refuses to uninstall while Provider/ProviderRevision/Function/FunctionRevision resources exist.
	if len(xp.Spec.Providers) > 0 || len(xp.Spec.Functions) > 0 {
		phase1Comps := make([]juggler.Component, 0, len(xp.Spec.Providers)+len(xp.Spec.Functions))
		phase1Comps = append(phase1Comps, buildProviderComponents(xp)...)
		phase1Comps = append(phase1Comps, buildFunctionComponents(xp)...)
		conditions, remaining, err := r.deleteComponents(ctx, mcpClient, xp, phase1Comps, false)
		if err != nil {
			return nil, err
		}
		if remaining {
			return conditions, errComponentRemaining
		}
		// Providers/Functions are gone, but revisions may still be terminating.
		if hasOrphans, err := hasProviderRevisions(ctx, mcpClient); err != nil {
			return nil, err
		} else if hasOrphans {
			return conditions, errComponentRemaining
		}
		if hasOrphans, err := hasFunctionRevisions(ctx, mcpClient); err != nil {
			return nil, err
		} else if hasOrphans {
			return conditions, errComponentRemaining
		}
	}

	// Phase 2: All providers and functions are gone — delete everything else (Crossplane, secrets, DRC).
	comps, err := buildComponents(ctx, nil, r.PlatformCluster.Client(), xp, pc, r.ProviderNamespace, false)
	if err != nil {
		return nil, errors.Join(errors.New("failed to build components for Crossplane instance"), err)
	}
	conditions, remaining, err := r.deleteComponents(ctx, mcpClient, xp, comps, true)
	if err != nil {
		return nil, err
	}
	if remaining {
		return conditions, errComponentRemaining
	}
	return conditions, nil
}

func (r *CrossplaneReconciler) deleteComponents(ctx context.Context, mcpClient client.Client, xp *v1alpha1.Crossplane, comps []juggler.Component, ignoreKeepOnUninstall bool) ([]metav1.Condition, bool, error) {
	j, err := r.newJuggler(ctx, mcpClient, xp, comps)
	if err != nil {
		return nil, false, err
	}
	result := j.Reconcile(ctx)

	anyRemaining := false
	for _, cr := range result {
		if ignoreKeepOnUninstall {
			if kou, ok := cr.Component.(juggler.KeepOnUninstall); ok && kou.KeepOnUninstall() {
				continue
			}
		}
		if cr.Result != juggler.StatusDisabled {
			anyRemaining = true
		}
	}

	conditions := make([]metav1.Condition, 0, len(result))
	for _, cr := range result {
		conditions = append(conditions, cr.ToCondition())
	}
	return conditions, anyRemaining, nil
}

func hasProviderRevisions(ctx context.Context, mcpClient client.Client) (bool, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "pkg.crossplane.io",
		Version: "v1",
		Kind:    "ProviderRevision",
	})
	if err := mcpClient.List(ctx, list, client.Limit(1)); err != nil {
		if apimeta.IsNoMatchError(err) {
			return false, nil
		}
		return false, err
	}
	return len(list.Items) > 0, nil
}

func hasFunctionRevisions(ctx context.Context, mcpClient client.Client) (bool, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "pkg.crossplane.io",
		Version: "v1",
		Kind:    "FunctionRevision",
	})
	if err := mcpClient.List(ctx, list, client.Limit(1)); err != nil {
		if apimeta.IsNoMatchError(err) {
			return false, nil
		}
		return false, err
	}
	return len(list.Items) > 0, nil
}

func buildProviderComponents(xp *v1alpha1.Crossplane) []juggler.Component {
	comps := make([]juggler.Component, 0, len(xp.Spec.Providers))
	for _, provider := range xp.Spec.Providers {
		comps = append(comps, &component.CrossplaneProvider{
			Config:  provider,
			Enabled: false,
		})
	}
	return comps
}

func buildFunctionComponents(xp *v1alpha1.Crossplane) []juggler.Component {
	comps := make([]juggler.Component, 0, len(xp.Spec.Functions))
	for _, function := range xp.Spec.Functions {
		comps = append(comps, &component.CrossplaneFunction{
			Config:  function,
			Enabled: false,
		})
	}
	return comps
}

func (r *CrossplaneReconciler) createOrUpdateCrossplaneInstance(ctx context.Context, credRef *corev1.SecretReference, mcpClient client.Client, xp *v1alpha1.Crossplane, pc *v1alpha1.ProviderConfig) ([]metav1.Condition, error) {
	comps, err := buildComponents(ctx, credRef, r.PlatformCluster.Client(), xp, pc, r.ProviderNamespace, true)
	if err != nil {
		return nil, errors.Join(errors.New("failed to build components for Crossplane instance"), err)
	}
	j, err := r.newJuggler(ctx, mcpClient, xp, comps)
	if err != nil {
		return nil, err
	}
	result := j.Reconcile(ctx)

	conditions := []metav1.Condition{}
	for _, componentResult := range result {
		if !componentResult.Component.IsEnabled() && componentResult.Result == juggler.StatusDisabled {
			// Component is not enabled and has never been installed or was disabled before being installed.
			// Don't output a condition in this case.
			continue
		}
		c := componentResult.ToCondition()
		if componentResult.Result == juggler.StatusUninstalled {
			// Component was cleanly removed. Emit Status=True so the condition overwrites any
			// stale "Healthy/Installed" condition and does not block phase computation.
			c.Status = metav1.ConditionTrue
		}
		conditions = append(conditions, c)
	}

	return conditions, nil
}

//nolint:gocyclo,prealloc
func (r *CrossplaneReconciler) newJuggler(ctx context.Context, mcpClient client.Client, xp *v1alpha1.Crossplane, components []juggler.Component) (*juggler.Juggler, error) {
	logger := log.FromContext(ctx)
	jug := juggler.NewJuggler(logger, juggler.NewEventRecorder(r.Recorder, xp))

	jug.RegisterComponent(components...)

	logger.V(1).Info("Registered components for Crossplane instance",
		"componentCount", len(components),
		"crossplaneName", xp.Name,
		"crossplaneNamespace", xp.Namespace)

	r.registerReconcilers(jug, logger, mcpClient)

	if err := jug.RegisterOrphanedComponents(ctx); err != nil {
		return nil, err
	}

	return jug, nil
}

// buildComponents builds the components for the Crossplane instance based on its spec and the ProviderConfig.
//
//nolint:gocyclo
func buildComponents(ctx context.Context, credRef *corev1.SecretReference, client client.Client, xp *v1alpha1.Crossplane, pc *v1alpha1.ProviderConfig, podNS string, enabled bool) ([]juggler.Component, error) {
	comps := make([]juggler.Component, 0)

	prefixedChartPullSecret, err := prefixChartPullSecretName(credRef)
	if err != nil {
		return nil, err
	}

	var imagePullSecretNames []string
	var imagePullSecrets []corev1.LocalObjectReference
	if credRef != nil && credRef.Name != "" {
		imagePullSecretNames = []string{credRef.Name}
		imagePullSecrets = []corev1.LocalObjectReference{{Name: credRef.Name}}
	}

	xpComp := &component.Crossplane{
		Enabled:              enabled,
		Config:               &xp.Spec,
		ChartPullSecretName:  prefixedChartPullSecret,
		ImagePullSecretNames: imagePullSecretNames,
		RepositoryOverride:   pc.Spec.RepositoryOverride,
		CABundleRef:          pc.Spec.CABundleRef,
	}
	comps = append(comps, xpComp)

	comps = append(comps, buildAllSecretComponents(ctx, client, xpComp.IsEnabled(), credRef, prefixedChartPullSecret)...)

	cm := createCustomCAConfigMap(client, podNS, pc, xpComp.IsEnabled())
	if cm != nil {
		comps = append(comps, cm)
	}

	// create default DeploymentRuntimeConfig with potential customCA configuration
	defaultDRC := &component.DeploymentRuntimeConfig{
		Enabled: xpComp.IsEnabled(),
		Name:    "default",
		Config:  &crossplanev1beta1.DeploymentRuntimeConfigSpec{}, // empty by default,
	}
	configureDRCForCustomCA(defaultDRC, pc)
	comps = append(comps, defaultDRC)

	if xp.Spec.Providers != nil {
		for _, provider := range xp.Spec.Providers {
			pi := pollIntervalForProvider(pc, provider.Name)
			drc := &component.DeploymentRuntimeConfig{
				Enabled:      xpComp.IsEnabled(),
				Name:         provider.Name,
				PollInterval: pi,
				Config: &crossplanev1beta1.DeploymentRuntimeConfigSpec{
					ServiceAccountTemplate: &crossplanev1beta1.ServiceAccountTemplate{
						Metadata: &crossplanev1beta1.ObjectMeta{
							Name: &provider.Name,
						},
					},
				},
			}
			configureDRCForCustomCA(drc, pc)
			comps = append(comps, drc, &component.CrossplaneProvider{
				Config:      provider,
				Enabled:     xpComp.IsEnabled(),
				PullSecrets: imagePullSecrets,
			})
		}
	}

	if xp.Spec.Functions != nil {
		for _, function := range xp.Spec.Functions {
			drc := &component.DeploymentRuntimeConfig{
				Enabled: xpComp.IsEnabled(),
				Name:    function.Name,
				Config: &crossplanev1beta1.DeploymentRuntimeConfigSpec{
					ServiceAccountTemplate: &crossplanev1beta1.ServiceAccountTemplate{
						Metadata: &crossplanev1beta1.ObjectMeta{
							Name: &function.Name,
						},
					},
				},
			}
			configureDRCForCustomCA(drc, pc)
			comps = append(comps, drc, &component.CrossplaneFunction{
				Config:      function,
				Enabled:     xpComp.IsEnabled(),
				PullSecrets: imagePullSecrets,
			})
		}
	}
	return comps, nil
}

func prefixChartPullSecretName(ref *corev1.SecretReference) (string, error) {
	if ref == nil || ref.Name == "" {
		return "", nil
	}
	name, err := prefixSecretName(ref.Name)
	if err != nil {
		return "", fmt.Errorf("error generating secret name: %w", err)
	}
	return name, nil
}

func pollIntervalForProvider(pc *v1alpha1.ProviderConfig, name string) *metav1.Duration {
	for _, ap := range pc.Spec.Providers.Settings {
		if ap.Name == name && ap.InitialPollInterval != nil {
			if ap.InitialPollInterval.Duration < time.Minute {
				return &metav1.Duration{Duration: time.Minute}
			}
			return ap.InitialPollInterval
		}
	}
	return nil
}

func buildAllSecretComponents(ctx context.Context, cl client.Client, enabled bool, credRef *corev1.SecretReference, prefixedChartPullSecret string) []juggler.Component {
	if credRef == nil || credRef.Name == "" {
		return nil
	}
	return []juggler.Component{
		&component.Secret{
			SourceClient: cl,
			Source:       types.NamespacedName{Name: credRef.Name, Namespace: credRef.Namespace},
			Target:       types.NamespacedName{Name: credRef.Name, Namespace: component.CrossplaneNamespace},
			Enabled:      enabled,
		},
		&component.PlatformSecret{
			SourceClient: cl,
			Source:       types.NamespacedName{Name: credRef.Name, Namespace: credRef.Namespace},
			Target:       types.NamespacedName{Name: prefixedChartPullSecret, Namespace: rcontext.TenantNamespace(ctx)},
			Enabled:      enabled,
		},
	}
}

func createCustomCAConfigMap(client client.Client, podNs string, pc *v1alpha1.ProviderConfig, enabled bool) juggler.Component {
	if pc.Spec.CABundleRef != nil {
		cm := &component.ConfigMap{
			Enabled:      enabled,
			SourceClient: client,
			Source: types.NamespacedName{
				Name:      pc.Spec.CABundleRef.Name,
				Namespace: podNs,
			},
			Target: types.NamespacedName{
				Name:      crossplane.CABundleConfigMapName, // ConfigMap is always renamed to constant value
				Namespace: components.CrossplaneNamespace,
			},
		}
		return cm
	}
	return nil
}

func configureDRCForCustomCA(drc *component.DeploymentRuntimeConfig, pc *v1alpha1.ProviderConfig) {
	if pc.Spec.CABundleRef != nil {
		drc.Config.DeploymentTemplate = crossplane.GetDeploymentTemplateForCABundleRef(&corev1.ConfigMapKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{
				Name: crossplane.CABundleConfigMapName, // ConfigMap is always renamed to constant value
			},
			Key: pc.Spec.CABundleRef.Key,
		})
	}
}

func (r *CrossplaneReconciler) registerReconcilers(juggler *juggler.Juggler, logger logr.Logger, mcpClient client.Client) {
	fr := fluxcd.NewFluxReconciler(logger, r.PlatformCluster.Client(), mcpClient, sputils.LabelComponentName).
		WithLabelFunc(sputils.LabelFunc(sputils.LabelManagedByValue))
	fr.RegisterType(
		&component.Crossplane{},
	)
	juggler.RegisterReconciler(fr)

	or := object.NewReconciler(logger, mcpClient, sputils.LabelComponentName).
		WithLabelFunc(sputils.LabelFunc(sputils.LabelManagedByValue))
	or.RegisterType(
		&component.Secret{},
		&component.ConfigMap{},
		&component.CrossplaneProvider{},
		&component.CrossplaneFunction{},
		&component.DeploymentRuntimeConfig{},
	)
	juggler.RegisterReconciler(or)

	por := object.NewReconciler(logger, r.PlatformCluster.Client(), sputils.LabelComponentName).
		WithLabelFunc(sputils.LabelFunc(sputils.LabelManagedByValue))
	por.RegisterType(
		&component.PlatformSecret{},
	)
	juggler.RegisterReconciler(por)
}

// SetupWithManager sets up the controller with the Manager.
func (r *CrossplaneReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.ClusterAccessReconciler = clusteraccess.NewClusterAccessReconciler(r.PlatformCluster.Client(), clusterAccessReconcilerName)
	r.ClusterAccessReconciler.
		WithMCPScheme(scheme.MCP).
		WithRetryInterval(10 * time.Second).
		WithMCPPermissions(getMCPPermissions()).
		WithMCPRoleRefs(getMCPRoleRefs()).
		SkipWorkloadCluster()

	// Initialize smart requeue store with sensible defaults:
	// - Min interval: 1 seconds (quick retry for transient issues)
	// - Max interval: 5 minutes (cap on maximum wait time)
	// - Multiplier: 1.3 (exponential backoff)
	r.RequeueStore = smartrequeue.NewStore(1*time.Second, 5*time.Minute, 1.3)

	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.Crossplane{}).
		WatchesRawSource(source.Channel(r.RecieveEventsChannel, &handler.EnqueueRequestForObject{})).
		WatchesRawSource(source.Kind(
			r.PlatformCluster.Cluster().GetCache(),
			&corev1.Secret{},
			handler.TypedEnqueueRequestsFromMapFunc(r.mapSecretToRequests),
			ctrlutils.ToTypedPredicate[*corev1.Secret](
				predicate.NewPredicateFuncs(func(obj client.Object) bool {
					return obj.GetNamespace() == r.ProviderNamespace
				}),
			),
		)).
		Complete(r)
}

func (r *CrossplaneReconciler) mapSecretToRequests(ctx context.Context, secret *corev1.Secret) []ctrl.Request {
	log := log.FromContext(ctx)

	pc := &v1alpha1.ProviderConfig{}
	if err := r.PlatformCluster.Client().Get(ctx, types.NamespacedName{Name: r.ProviderName}, pc); err != nil {
		if !apierrors.IsNotFound(err) {
			log.Error(err, "failed to get ProviderConfig while mapping secret")
		}
		return nil
	}

	resolver, err := sputils.NewResolver(pc, r.PlatformCluster, r.ProviderName, r.ProviderNamespace)
	if err != nil {
		log.Error(err, "failed to create resolver")
		return nil
	}

	credRef, err := resolver.Credentials(ctx)
	if err != nil {
		log.Error(err, "failed to resolve credentials while mapping secret")
		return nil
	}
	if credRef == nil {
		return nil
	}

	if secret.GetName() != credRef.Name || secret.GetNamespace() != credRef.Namespace {
		return nil
	}

	crossplanesList := &v1alpha1.CrossplaneList{}
	if err := r.OnboardingCluster.Client().List(ctx, crossplanesList); err != nil {
		log.Error(err, "failed to list Crossplane resources")
		return nil
	}

	log.Info("Source secret changed, triggering reconciliation for all Crossplane instances")

	requests := make([]ctrl.Request, 0, len(crossplanesList.Items))
	for _, crossplaneInstance := range crossplanesList.Items {
		requests = append(requests, ctrl.Request{
			NamespacedName: types.NamespacedName{Name: crossplaneInstance.Name, Namespace: crossplaneInstance.Namespace},
		})
	}
	return requests
}

func getMCPPermissions() []clustersv1alpha1.PermissionsRequest {
	defaultVerbs := []string{"get", "list", "watch", "create", "update", "patch", "delete"}

	return []clustersv1alpha1.PermissionsRequest{
		{
			Rules: []rbac.PolicyRule{
				{
					APIGroups: []string{"*"},
					Resources: []string{"*"},
					Verbs:     defaultVerbs,
				},
			},
		},
	}
}

func getMCPRoleRefs() []commonapi.RoleRef {
	return []commonapi.RoleRef{
		{
			Kind: "ClusterRole",
			Name: "cluster-admin",
		},
	}
}

// GetResolverFunc returns a VersionResolverFn that resolves component versions via OCM discovery.
func (r *CrossplaneReconciler) GetResolverFunc(ctx context.Context, resolver discovery.Resolver, repositoryOverride string) v1beta1.VersionResolverFn {
	return func(componentName string, version string) (v1beta1.ComponentVersion, error) {
		switch {
		case componentName == component.CrossplaneRelease:
			return resolveChart(ctx, resolver, v1alpha1.DiscoveryIDCrossplane, version)

		case strings.HasPrefix(componentName, crossplane.ProviderPrefix):
			name := strings.TrimPrefix(componentName, crossplane.ProviderPrefix)
			return resolveImage(ctx, resolver, v1alpha1.DiscoveryIDProviders, name, version, repositoryOverride)

		case strings.HasPrefix(componentName, crossplane.FunctionPrefix):
			name := strings.TrimPrefix(componentName, crossplane.FunctionPrefix)
			return resolveImage(ctx, resolver, v1alpha1.DiscoveryIDFunctions, name, version, repositoryOverride)

		default:
			return v1beta1.ComponentVersion{}, fmt.Errorf("specified component %q version %q was not a valid provider or function", componentName, version)
		}
	}
}

func resolveChart(ctx context.Context, resolver discovery.Resolver, discoveryID, version string) (v1beta1.ComponentVersion, error) {
	chartURL, err := resolver.AccessURL(ctx, discoveryID, discovery.TypeChart, version)
	if errors.Is(err, discovery.ErrComponentNotFound) {
		return unavailableVersion(ctx, resolver, discoveryID, discoveryID, version)
	}
	if err != nil {
		return v1beta1.ComponentVersion{}, fmt.Errorf("could not resolve %s chart resource: %w", discoveryID, err)
	}
	return v1beta1.ComponentVersion{
		OCIURL:  chartURL,
		Version: version,
	}, nil
}

func resolveImage(ctx context.Context, resolver discovery.Resolver, discoveryID, componentName, version, repositoryOverride string) (v1beta1.ComponentVersion, error) {
	imageURL, err := resolver.AccessURL(ctx, discoveryID, discovery.TypeImage, version, discovery.WithComponentMatchLabelValue(componentName))
	if err == nil {
		oImageURL, err := overrideRepository(imageURL, repositoryOverride)
		if err != nil {
			return v1beta1.ComponentVersion{}, fmt.Errorf("failed to override imageURL %q with repository %q: %w", imageURL, repositoryOverride, err)
		}
		return v1beta1.ComponentVersion{
			DockerRef: oImageURL,
			Version:   version,
		}, nil
	}
	if !errors.Is(err, discovery.ErrComponentNotFound) {
		return v1beta1.ComponentVersion{}, fmt.Errorf("could not resolve %s image resource: %w", discoveryID, err)
	}
	return unavailableVersion(ctx, resolver, discoveryID, componentName, version, discovery.WithComponentMatchLabelValue(componentName))
}

func unavailableVersion(ctx context.Context, resolver discovery.Resolver, discoveryID, componentName, version string, opts ...discovery.ResolveOption) (v1beta1.ComponentVersion, error) {
	available, err := resolver.ListComponentVersions(ctx, discoveryID, opts...)
	if err != nil {
		return v1beta1.ComponentVersion{}, fmt.Errorf("failed to list versions for component %q: %w", componentName, err)
	}
	return v1beta1.ComponentVersion{}, fmt.Errorf("%w: component %q version %q is not available, available versions: %v", errutils.ErrInvalidUserInput, componentName, version, available)
}

// overrideRepository rewrites imageURL to live under repositoryOverride, keeping only the
// images final path segment plus its tag and/or digest. It returns imageURL unchanged when
// repositoryOverride is empty.
func overrideRepository(imageURL, repositoryOverride string) (string, error) {
	if repositoryOverride == "" {
		return imageURL, nil
	}
	imageName, tag, digest, err := image.ParseImage(imageURL)
	if err != nil {
		return "", fmt.Errorf("failed to parse imageUrl %q: %w", imageURL, err)
	}
	name := imageName[strings.LastIndex(imageName, "/")+1:]
	result := strings.TrimSuffix(repositoryOverride, "/") + "/" + name
	if tag != "" {
		result += ":" + tag
	}
	if digest != "" {
		result += "@" + digest
	}
	return result, nil
}

const placeholderOCIURL = "placeholder:deletion"

func tolerantResolverFunc(fn v1beta1.VersionResolverFn) v1beta1.VersionResolverFn {
	return func(componentName string, version string) (v1beta1.ComponentVersion, error) {
		comp, err := fn(componentName, version)
		if err != nil {
			return v1beta1.ComponentVersion{
				OCIURL:    placeholderOCIURL,
				DockerRef: placeholderOCIURL,
				Version:   version,
			}, nil
		}
		return comp, nil
	}
}

func (r *CrossplaneReconciler) ensureFinalizer(ctx context.Context, object client.Object, finalizer string) error {
	updated := controllerutil.AddFinalizer(object, finalizer)
	if updated {
		return r.OnboardingCluster.Client().Update(ctx, object)
	}
	return nil
}

func (r *CrossplaneReconciler) removeFinalizer(ctx context.Context, object client.Object, finalizer string) error {
	updated := controllerutil.RemoveFinalizer(object, finalizer)
	if updated {
		return r.OnboardingCluster.Client().Update(ctx, object)
	}
	return nil
}

func (r *CrossplaneReconciler) hasFinalizer(object client.Object, finalizer string) bool {
	return controllerutil.ContainsFinalizer(object, finalizer)
}

// prefixSecretName adds the "sp-crossplane-" prefix to the given secret name
// to prevent name collisions in namespaces where multiple service providers operate.
// If the resulting name exceeds 63 characters (K8s limit), it will be truncated
// and a hash suffix appended for uniqueness via ShortenToXCharacters.
func prefixSecretName(secretName string) (string, error) {
	return ctrlutils.ShortenToXCharacters(fmt.Sprintf("%s%s", secretNamePrefix, secretName), ctrlutils.K8sMaxNameLength)
}
