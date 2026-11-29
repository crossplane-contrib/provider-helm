/*
Copyright 2020 The Crossplane Authors.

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

package release

import (
	"context"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/release/common"
	release "helm.sh/helm/v4/pkg/release/v1"
	"helm.sh/helm/v4/pkg/storage/driver"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ktype "sigs.k8s.io/kustomize/api/types"

	"github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/feature"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/statemetrics"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"

	kubeclient "github.com/crossplane-contrib/provider-kubernetes/pkg/kube/client"

	"github.com/crossplane-contrib/provider-helm/apis/namespaced/release/v1beta1"
	namespacedv1beta1 "github.com/crossplane-contrib/provider-helm/apis/namespaced/v1beta1"
	helmClient "github.com/crossplane-contrib/provider-helm/pkg/clients/helm"
	"github.com/crossplane-contrib/provider-helm/pkg/clients/registryauth"
)

const (
	defaultWaitTimeout = 5 * time.Minute

	helmReleaseNameAnnotation      = helmClient.OwnerAnnotationReleaseName
	helmReleaseNamespaceAnnotation = helmClient.OwnerAnnotationReleaseNamespace
	helmNamespaceLabel             = helmClient.OwnerLabelManagedBy
	helmProviderName               = "provider-helm"
)

const (
	errNilClientBuilder           = "a client builder is required"
	errNotRelease                 = "managed resource is not a Release custom resource"
	errGetProviderConfig          = "cannot get provider config"
	errNewHelmClient              = "cannot create new Helm client"
	errFailedToGetLastRelease     = "failed to get last helm release"
	errLastReleaseIsNil           = "last helm release is nil"
	errFailedToCheckIfUpToDate    = "failed to check if release is up to date"
	errFailedToCheckOwnership     = "failed to check ownership of release resources"
	errFailedToInstall            = "failed to install release"
	errFailedToUpgrade            = "failed to upgrade release"
	errFailedToUninstall          = "failed to uninstall release"
	errFailedToGetRepoCreds       = "failed to get user name and password from secret reference"
	errFailedToComposeValues      = "failed to compose values"
	errBuildKubeForProviderConfig = "cannot build kube client for provider config"
	errResolveCABundle            = "cannot resolve spec.forProvider.caBundle"

	defaultCABundleKey         = "ca.crt"
	errFailedToTrackUsage      = "cannot track provider config usage"
	errFailedToLoadPatches     = "failed to load patches"
	errFailedToUpdatePatchSha  = "failed to update patch sha"
	errFailedToLateInitialize  = "failed to update chart spec with late-initialized values"
	errFailedToCreateNamespace = "failed to create namespace for release"
	errInvalidUserLabels       = "invalid spec.forProvider.labels"
)

// Setup adds a controller that reconciles Release managed resources.
func Setup(mgr ctrl.Manager, o controller.Options, timeout time.Duration, clientBuilder kubeclient.Builder) error {
	if clientBuilder == nil {
		return errors.New(errNilClientBuilder)
	}
	name := managed.ControllerName(v1beta1.ReleaseGroupKind)

	reconcilerOptions := []managed.ReconcilerOption{
		managed.WithExternalConnector(&connector{
			client:          mgr.GetClient(),
			logger:          o.Logger,
			usage:           resource.NewProviderConfigUsageTracker(mgr.GetClient(), &namespacedv1beta1.ProviderConfigUsage{}),
			clientBuilder:   clientBuilder,
			newHelmClientFn: helmClient.NewClient,
		}),
		managed.WithPollInterval(o.PollInterval),
		managed.WithLogger(o.Logger.WithValues("controller", name)),
		managed.WithRecorder(event.NewAPIRecorder(mgr.GetEventRecorderFor(name))),
		managed.WithTimeout(timeout),
		managed.WithMetricRecorder(o.MetricOptions.MRMetrics),
		managed.WithDeterministicExternalName(true),
	}

	if o.Features.Enabled(feature.EnableAlphaChangeLogs) {
		reconcilerOptions = append(reconcilerOptions, managed.WithChangeLogger(o.ChangeLogOptions.ChangeLogger))
	}

	if o.Features.Enabled(feature.EnableBetaManagementPolicies) {
		reconcilerOptions = append(reconcilerOptions, managed.WithManagementPolicies())
	}

	if err := mgr.Add(statemetrics.NewMRStateRecorder(
		mgr.GetClient(), o.Logger, o.MetricOptions.MRStateMetrics, &v1beta1.ReleaseList{}, o.MetricOptions.PollStateMetricInterval)); err != nil {
		return err
	}

	r := managed.NewReconciler(mgr,
		resource.ManagedKind(v1beta1.ReleaseGroupVersionKind),
		reconcilerOptions...,
	)

	return ctrl.NewControllerManagedBy(mgr).
		Named(name).
		For(&v1beta1.Release{}).
		WithOptions(o.ForControllerRuntime()).
		WithEventFilter(resource.DesiredStateChanged()).
		Complete(r)
}

// SetupGated adds a controller that reconciles ProviderConfigs by accounting for
// their current usage.
func SetupGated(mgr ctrl.Manager, o controller.Options, timeout time.Duration, clientBuilder kubeclient.Builder) error {
	if clientBuilder == nil {
		return errors.New(errNilClientBuilder)
	}
	o.Gate.Register(func() {
		if err := Setup(mgr, o, timeout, clientBuilder); err != nil {
			mgr.GetLogger().Error(err, "unable to setup reconciler", "gvk", v1beta1.ReleaseGroupVersionKind.String())
		}
	}, v1beta1.ReleaseGroupVersionKind)
	return nil
}

type connector struct {
	logger logging.Logger
	client client.Client
	usage  resource.ModernTracker

	clientBuilder   kubeclient.Builder
	newHelmClientFn func(log logging.Logger, config *rest.Config, helmArgs ...helmClient.ArgsApplier) (helmClient.Client, error)
}

func withRelease(cr *v1beta1.Release) helmClient.ArgsApplier {
	return func(config *helmClient.Args) {
		// Default to the Managed Release's own namespace.
		config.Namespace = cr.Namespace
		if cr.Spec.ForProvider.Namespace != "" {
			// Use the namespace specified in the Managed Release spec, if set.
			config.Namespace = cr.Spec.ForProvider.Namespace
		}

		config.Wait = cr.Spec.ForProvider.Wait
		config.Timeout = waitTimeout(cr)
		config.SkipCRDs = cr.Spec.ForProvider.SkipCRDs
		config.SkipSchemaValidation = cr.Spec.ForProvider.SkipSchemaValidation
		config.InsecureSkipTLSVerify = cr.Spec.ForProvider.InsecureSkipTLSVerify
		config.PlainHTTP = cr.Spec.ForProvider.PlainHTTP
		config.MaxHistory = cr.Spec.ForProvider.MaxHistory
		config.SSAForceConflicts = cr.Spec.ForProvider.SSAForceConflicts
	}
}

func withCABundle(caBundle []byte) helmClient.ArgsApplier {
	return func(config *helmClient.Args) {
		config.CABundle = caBundle
	}
}

// deployOptions decides the per-deploy inputs from the Release as it stands at
// deploy time rather than at Connect: Observe has already rehydrated
// status.atProvider from the release labels on this same object, so this sees
// that ownership was already taken even on the reconcile right after Create,
// when crossplane-runtime has reverted the status written there.
//
// TakeOwnership is exercised only for the deploy that performs the initial
// adoption - the spec requests it and nothing has recorded it yet. The gate
// then closes for the rest of the release's life. Re-stamping a resource
// another actor overstamped needs no adoption flag: Helm force-stamps
// ownership metadata on every upgrade (setMetadataVisitor with force), so
// Observe reporting such drift as out of date - which triggers the upgrade -
// is what repairs it. Keeping adoption one-shot in the other direction is
// equally deliberate: an adopt-every-time deploy would silently take over any
// pre-existing object a chart bump starts rendering, which is the failure
// mode this flag's original one-shot design existed to prevent.
func deployOptions(cr *v1beta1.Release) helmClient.DeployOptions {
	// Only take ownership if requested AND not already taken: adoption is a
	// one-time operation; see the doc above for why later deploys must not
	// exercise it.
	takeOwnership := cr.Spec.ForProvider.TakeOwnership && !cr.Status.AtProvider.OwnershipTaken
	return helmClient.DeployOptions{
		TakeOwnership: takeOwnership,
		Labels:        releaseLabels(cr.Spec.ForProvider.Chart, ownershipTaken(cr), cr.Spec.ForProvider.Labels),
	}
}

// ownershipTaken reports whether adoption has happened for the release once a
// deploy of cr succeeds: on an earlier deploy or on this one. Recording it on
// every such deploy also back-fills the label on releases adopted before label
// support, whose only record of it is the persisted status. The label is how
// deployOptions' one-shot gate stays closed on later reconciles, where the
// runtime may have reverted the status.
func ownershipTaken(cr *v1beta1.Release) bool {
	return cr.Status.AtProvider.OwnershipTaken || cr.Spec.ForProvider.TakeOwnership
}

// releaseLabels computes the custom release labels for a deploy. The digest
// and URL labels always carry the current spec-derived value, empty when the
// spec has none, so that every release this provider deployed carries them
// and a later pin, unpin or URL change is detected as drift against them. The
// ownership label is sticky: it is only ever added, recording that adoption
// happened. The user labels from spec.forProvider.labels come first, each with
// the marker that records the provider applied it; the provider's own are set
// over them, although validation already keeps their keys apart.
func releaseLabels(chart v1beta1.ChartSpec, ownershipTaken bool, userLabels map[string]string) map[string]string {
	labels := helmClient.MarkUserLabels(userLabels)
	labels[helmClient.LabelDigestHash] = helmClient.EncodeDigestLabel(helmClient.EffectiveChartDigest(chart.URL, chart.Digest))
	labels[helmClient.LabelURLHash] = helmClient.EncodeURLLabel(chart.URL)
	if ownershipTaken {
		labels[helmClient.LabelOwnershipTaken] = "true"
	}
	return labels
}

func (c *connector) Connect(ctx context.Context, mg resource.Managed) (managed.ExternalClient, error) { //nolint:gocyclo
	cr, ok := mg.(*v1beta1.Release)
	if !ok {
		return nil, errors.New(errNotRelease)
	}
	l := c.logger.WithValues("request", cr.Name)

	l.Debug("Connecting")

	pcSpec, err := helmClient.ResolveProviderConfig(ctx, c.client, nil, c.usage, mg)
	if err != nil {
		return nil, errors.Wrap(err, "failed to resolve provider config")
	}

	k, rc, err := c.clientBuilder.KubeForProviderConfig(ctx, *pcSpec)
	if err != nil {
		return nil, errors.Wrap(err, errBuildKubeForProviderConfig)
	}

	appliers := []helmClient.ArgsApplier{withRelease(cr)}
	// Connect runs before every operation, including uninstall - which never
	// pulls a chart and so never needs CABundle. Skip resolving it once the
	// Release is being deleted: if its ConfigMap/Secret source was removed
	// first (a common ordering), resolving here would fail Connect and the
	// Release could never be deleted, stuck on its finalizer indefinitely.
	if cr.Spec.ForProvider.CABundle != nil && !meta.WasDeleted(cr) {
		caBundle, err := getDataValueFromSource(ctx, c.client, *cr.Spec.ForProvider.CABundle, defaultCABundleKey, cr.Namespace)
		if err != nil {
			return nil, errors.Wrap(err, errResolveCABundle)
		}
		appliers = append(appliers, withCABundle([]byte(caBundle)))
	}

	h, err := c.newHelmClientFn(c.logger, rc, appliers...)
	if err != nil {
		return nil, errors.Wrap(err, errNewHelmClient)
	}

	return &helmExternal{
		logger:    l,
		localKube: c.client,
		kube:      k,
		helm:      h,
		patch:     newPatcher(),
	}, nil
}

type helmExternal struct {
	logger    logging.Logger
	localKube client.Client
	kube      client.Client
	helm      helmClient.Client
	patch     Patcher
}

func (e *helmExternal) Disconnect(ctx context.Context) error {
	return nil
}

// checkOwnershipDrift reports whether a resource rendered by rel carries
// ownership metadata that names another actor, and so needs a deploy to be
// re-stamped back to this release. It runs only when
// spec.forProvider.takeOwnership is set and no deploy is owed from other
// causes: with spec drift a deploy is already happening, and will re-stamp the
// metadata whether this is checked or not, so the lookups could not change the
// observation's outcome. Releases still on client-side apply are excluded
// inside OwnershipDrifted itself: their upgrades cannot repair the drift,
// so reporting it would degrade a healthy release into a retry loop.
//
// The drift is deliberately kept out of status.synced and the Available
// condition, which describe the release against its spec: the release is
// still the chart, values and version that were asked for, and its workloads
// are still running. What a resource stamped by somebody else needs is a
// deploy, so it only forces the observation out of date. Without this the
// drift is invisible, as Helm validates ownership only for resources it is
// about to create - and the repair itself needs no adoption: the upgrade
// force-restamps ownership on every rendered resource. Note that if the
// contended metadata is held by another server-side apply field manager, an
// upgrade repairs it only when ssaForceConflicts is set; otherwise the
// upgrade errors, the release goes to failed state on a poll the provider
// previously left idle, and state stays failed until the conflict is
// resolved (set ssaForceConflicts, or remove the field from the spec).
func (e *helmExternal) checkOwnershipDrift(ctx context.Context, cr *v1beta1.Release, rel *release.Release, specUpToDate bool) (bool, error) {
	if !cr.Spec.ForProvider.TakeOwnership || !specUpToDate {
		return false, nil
	}
	drifted, err := helmClient.OwnershipDrifted(ctx, e.kube, rel)
	if err != nil {
		return false, errors.Wrap(err, errFailedToCheckOwnership)
	}
	return drifted, nil
}

func (e *helmExternal) Observe(ctx context.Context, mg resource.Managed) (managed.ExternalObservation, error) {
	cr, ok := mg.(*v1beta1.Release)
	if !ok {
		return managed.ExternalObservation{}, errors.New(errNotRelease)
	}

	e.logger.Debug("Observing")

	rel, err := e.helm.GetLastRelease(meta.GetExternalName(cr))
	if errors.Is(err, driver.ErrReleaseNotFound) {
		return managed.ExternalObservation{
			ResourceExists: false,
		}, nil
	}

	if err != nil {
		return managed.ExternalObservation{}, errors.Wrap(err, errFailedToGetLastRelease)
	}

	if rel == nil {
		return managed.ExternalObservation{}, errors.New(errLastReleaseIsNil)
	}

	// generateObservation reconstructs the observation from the Helm release,
	// which has no notion of OCI digest or ownership adoption; both are
	// rehydrated from the labels written at deploy time, falling back to the
	// previously persisted status for releases that predate label support.
	lastDigest := cr.Status.AtProvider.Digest
	lastOwnershipTaken := cr.Status.AtProvider.OwnershipTaken
	cr.Status.AtProvider = generateObservation(rel)
	rehydrateFromLabels(cr, rel, lastDigest, lastOwnershipTaken)

	// Determining whether the release is up to date may involve reading values
	// from secrets, configmaps, etc. This will fail if said dependencies have
	// been deleted. We don't need to determine whether we're up to date in
	// order to delete the release, so if we know we're about to be deleted we
	// return early to avoid blocking unnecessarily on missing dependencies.
	if meta.WasDeleted(cr) {
		return managed.ExternalObservation{ResourceExists: true}, nil
	}

	s, err := isUpToDate(ctx, e.logger, e.localKube, &cr.Spec, rel, cr.Status, cr.Namespace)
	if err != nil {
		return managed.ExternalObservation{}, errors.Wrap(err, errFailedToCheckIfUpToDate)
	}
	cr.Status.Synced = s

	ownershipDrifted, err := e.checkOwnershipDrift(ctx, cr, rel, s)
	if err != nil {
		return managed.ExternalObservation{}, err
	}

	cd := managed.ConnectionDetails{}
	if cr.Status.AtProvider.State == common.StatusDeployed && s {
		cr.Status.Failed = 0

		cd, err = connectionDetails(ctx, e.kube, cr.Spec.ConnectionDetails, rel.Name, rel.Namespace)
		if err != nil {
			return managed.ExternalObservation{}, errors.Wrap(err, "cannot get connection details")
		}
		cr.Status.SetConditions(xpv2.Available().WithObservedGeneration(cr.GetGeneration()))
	} else {
		cr.Status.SetConditions(xpv2.Unavailable().WithObservedGeneration(cr.GetGeneration()))
	}

	return managed.ExternalObservation{
		ResourceExists:    true,
		ResourceUpToDate:  cr.Status.Synced && !ownershipDrifted && !(shouldRollBack(cr) && !rollBackLimitReached(cr)),
		ConnectionDetails: cd,
	}, nil
}

type deployAction func(release string, chart *chart.Chart, vals map[string]interface{}, patches []ktype.Patch, opts helmClient.DeployOptions) (*release.Release, error)

func (e *helmExternal) deploy(ctx context.Context, cr *v1beta1.Release, action deployAction) (*release.Release, error) { //nolint:gocyclo // easier to follow as a unit
	// Checked before anything is pulled or deployed: Helm would apply the
	// chart's CRDs on install before the release Secret with the labels is
	// refused.
	if err := helmClient.ValidateUserLabels(cr.Spec.ForProvider.Labels); err != nil {
		return nil, errors.Wrap(err, errInvalidUserLabels)
	}

	cv, err := composeValuesFromSpec(ctx, e.localKube, cr.Spec.ForProvider.ValuesSpec, cr.Namespace)
	if err != nil {
		return nil, errors.Wrap(err, errFailedToComposeValues)
	}

	resolver := registryauth.NewResolver(e.localKube)
	creds, err := resolver.ResolveNamespaced(ctx, cr)
	if err != nil {
		return nil, errors.Wrap(err, errFailedToGetRepoCreds)
	}

	p, err := e.patch.getFromSpec(ctx, e.localKube, cr.Spec.ForProvider.PatchesFrom, cr.Namespace)
	if err != nil {
		return nil, errors.Wrap(err, errFailedToLoadPatches)
	}

	chart, err := e.helm.PullAndLoadChart(cr, creds)
	if err != nil {
		return nil, err
	}

	// Decided before late-initialization: its Update decodes the persisted
	// status back into cr, dropping what Observe rehydrated from the labels.
	opts := deployOptions(cr)
	taken := ownershipTaken(cr)

	// Check if LateInitialize is allowed by management policies
	mp := sets.New[xpv2.ManagementAction](cr.Spec.ManagementPolicies...)
	shouldLateInit := len(mp) == 0 || mp.HasAny(xpv2.ManagementActionLateInitialize, xpv2.ManagementActionAll)

	needsUpdate := false
	// Late-initialize only in repository mode. In URL mode the URL is the
	// sole source of truth: name and version are documented-ignored there,
	// and a late-initialized version would go stale on the first URL change,
	// making the release permanently drift against the new chart.
	if shouldLateInit && cr.Spec.ForProvider.Chart.URL == "" {
		if cr.Spec.ForProvider.Chart.Name == "" {
			cr.Spec.ForProvider.Chart.Name = chart.Metadata.Name
			needsUpdate = true
		}
		// Late-initialize version only when digest is NOT specified
		// When digest is specified, it's the source of truth and version becomes optional metadata
		// This prevents spec pollution and GitOps drift in digest-only workflows
		if cr.Spec.ForProvider.Chart.Version == "" && cr.Spec.ForProvider.Chart.Digest == "" {
			cr.Spec.ForProvider.Chart.Version = chart.Metadata.Version
			needsUpdate = true
		}
		// Note: When digest is used, the actual deployed version is stored in status.atProvider.version
		// for observability, but the spec is not modified to avoid drift in GitOps workflows
		// Digest is NOT late-initialized because:
		// 1. Chart metadata doesn't contain OCI digest
		// 2. Digest is user-specified for immutability
		// 3. Helm verifies digest during pull
	}

	if needsUpdate {
		if err := e.localKube.Update(ctx, cr); err != nil {
			return nil, errors.Wrap(err, errFailedToLateInitialize)
		}
	}

	rel, err := action(meta.GetExternalName(cr), chart, cv, p, opts)

	if err != nil {
		return nil, err
	}

	if rel == nil {
		return nil, errors.New(errLastReleaseIsNil)
	}

	sha, err := e.patch.shaOf(p)
	if err != nil {
		return nil, errors.Wrap(err, errFailedToUpdatePatchSha)
	}
	cr.Status.PatchesSha = sha
	cr.Status.AtProvider = generateObservation(rel)
	// Store the digest in status for drift detection
	cr.Status.AtProvider.Digest = helmClient.EffectiveChartDigest(cr.Spec.ForProvider.Chart.URL, cr.Spec.ForProvider.Chart.Digest)
	cr.Status.AtProvider.OwnershipTaken = taken

	return rel, nil
}

func (e *helmExternal) Create(ctx context.Context, mg resource.Managed) (managed.ExternalCreation, error) {
	cr, ok := mg.(*v1beta1.Release)
	if !ok {
		return managed.ExternalCreation{}, errors.New(errNotRelease)
	}

	e.logger.Debug("Creating")

	if !cr.Spec.ForProvider.SkipCreateNamespace {
		if err := e.createNamespace(ctx, cr.Spec.ForProvider.Namespace); err != nil {
			return managed.ExternalCreation{}, errors.Wrap(err, errFailedToCreateNamespace)
		}
	}

	_, err := e.deploy(ctx, cr, e.helm.Install)
	return managed.ExternalCreation{}, errors.Wrap(err, errFailedToInstall)
}

func (e *helmExternal) Update(ctx context.Context, mg resource.Managed) (managed.ExternalUpdate, error) {
	cr, ok := mg.(*v1beta1.Release)
	if !ok {
		return managed.ExternalUpdate{}, errors.New(errNotRelease)
	}

	action, errFailedToDeploy := e.helm.Upgrade, errFailedToUpgrade
	if shouldRollBack(cr) {
		e.logger.Debug("Last release failed")
		if rollBackLimitReached(cr) {
			e.logger.Debug("Reached max rollback retries, will not retry")
			return managed.ExternalUpdate{}, nil
		}
		e.logger.Debug("Will rollback/uninstall to retry")
		cr.Status.Failed++
		// The retry runs below, in this same call: the managed reconciler
		// would otherwise only get to it after a full poll interval.
		// If it's the first revision of a Release, rollback would fail since there is no previous revision.
		// We need to uninstall to retry, and install again.
		if cr.Status.AtProvider.Revision == 1 {
			e.logger.Debug("Uninstalling")
			if err := e.helm.Uninstall(meta.GetExternalName(cr)); err != nil {
				return managed.ExternalUpdate{}, err
			}
			action, errFailedToDeploy = e.helm.Install, errFailedToInstall
		} else {
			e.logger.Debug("Rolling back to previous release version")
			if err := e.helm.Rollback(meta.GetExternalName(cr)); err != nil {
				return managed.ExternalUpdate{}, err
			}
		}
	}

	// Late-initialization in deploy reloads the persisted status, which
	// would drop the retry counted above.
	failed := cr.Status.Failed
	e.logger.Debug("Updating")
	rel, err := e.deploy(ctx, cr, action)
	cr.Status.Failed = failed
	if err != nil {
		return managed.ExternalUpdate{}, errors.Wrap(err, errFailedToDeploy)
	}

	// Once an update succeeds the managed reconciler waits a full poll
	// interval before observing again, and nothing watches the release. Mark
	// the release available now, on the same condition Observe uses, so it is
	// not reported unavailable, and without its connection details, until the
	// next poll.
	upToDate, err := isUpToDate(ctx, e.logger, e.localKube, &cr.Spec, rel, cr.Status, cr.Namespace)
	if err != nil {
		e.logger.Debug("Cannot check the upgraded release, leaving it to the next observation", "error", err)
		return managed.ExternalUpdate{}, nil
	}
	cr.Status.Synced = upToDate
	if cr.Status.AtProvider.State != common.StatusDeployed || !upToDate {
		return managed.ExternalUpdate{}, nil
	}
	cd, err := connectionDetails(ctx, e.kube, cr.Spec.ConnectionDetails, rel.Name, rel.Namespace)
	if err != nil {
		e.logger.Debug("Cannot get connection details after upgrade, leaving them to the next observation", "error", err)
		return managed.ExternalUpdate{}, nil
	}
	cr.Status.Failed = 0
	cr.Status.SetConditions(xpv2.Available().WithObservedGeneration(cr.GetGeneration()))
	return managed.ExternalUpdate{ConnectionDetails: cd}, nil
}

func (e *helmExternal) Delete(_ context.Context, mg resource.Managed) (managed.ExternalDelete, error) {
	cr, ok := mg.(*v1beta1.Release)
	if !ok {
		return managed.ExternalDelete{}, errors.New(errNotRelease)
	}

	e.logger.Debug("Deleting")

	return managed.ExternalDelete{}, errors.Wrap(e.helm.Uninstall(meta.GetExternalName(cr)), errFailedToUninstall)
}

func shouldRollBack(cr *v1beta1.Release) bool {
	return rollBackEnabled(cr) &&
		((cr.Status.Synced && cr.Status.AtProvider.State == common.StatusFailed) ||
			(cr.Status.AtProvider.State == common.StatusPendingInstall) ||
			(cr.Status.AtProvider.State == common.StatusPendingUpgrade))
}

func rollBackEnabled(cr *v1beta1.Release) bool {
	return cr.Spec.RollbackRetriesLimit != nil
}
func rollBackLimitReached(cr *v1beta1.Release) bool {
	return cr.Status.Failed >= *cr.Spec.RollbackRetriesLimit
}

func (e *helmExternal) createNamespace(ctx context.Context, name string) error {
	ns := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Labels: map[string]string{
				helmNamespaceLabel: helmProviderName,
			},
		},
	}

	return client.IgnoreAlreadyExists(e.kube.Create(ctx, ns))
}

func waitTimeout(cr *v1beta1.Release) time.Duration {
	if cr.Spec.ForProvider.WaitTimeout != nil {
		return cr.Spec.ForProvider.WaitTimeout.Duration
	}
	return defaultWaitTimeout
}
