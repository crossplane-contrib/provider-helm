/*
Copyright 2025 The Crossplane Authors.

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

package registryauth

import (
	"context"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-containerregistry/pkg/authn"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	clusterv1beta1 "github.com/crossplane-contrib/provider-helm/apis/cluster/release/v1beta1"
	namespacedv1beta1 "github.com/crossplane-contrib/provider-helm/apis/namespaced/release/v1beta1"
	helmClient "github.com/crossplane-contrib/provider-helm/pkg/clients/helm"
)

const (
	testNamespace  = "test-namespace"
	testSecretName = "test-secret"
	testUsername   = "testuser"
	testPassword   = "testpass"
	testChartRepo  = "oci://registry.example.com/charts"
	testChartName  = "my-chart"
	testChartVer   = "1.0.0"
)

var (
	errBoom = errors.New("boom")
)

func TestResolveNamespaced(t *testing.T) {
	type args struct {
		kube    client.Client
		release *namespacedv1beta1.Release
	}
	type want struct {
		creds *helmClient.RepoCreds
		err   error
	}

	cases := map[string]struct {
		args args
		want want
	}{
		"NoSecretUsesDefaultKeychain": {
			args: args{
				kube: &test.MockClient{},
				release: &namespacedv1beta1.Release{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-release",
						Namespace: testNamespace,
					},
					Spec: namespacedv1beta1.ReleaseSpec{
						ForProvider: namespacedv1beta1.ReleaseParameters{
							Chart: namespacedv1beta1.ChartSpec{
								Repository: testChartRepo,
								Name:       testChartName,
								Version:    testChartVer,
							},
						},
					},
				},
			},
			want: want{
				// DefaultKeychain returns empty creds for unknown registries
				creds: &helmClient.RepoCreds{},
				err:   nil,
			},
		},
		"UsernamePasswordSecret": {
			args: args{
				kube: &test.MockClient{
					MockGet: func(ctx context.Context, key client.ObjectKey, obj client.Object) error {
						if s, ok := obj.(*corev1.Secret); ok && key.Name == testSecretName {
							s.Data = map[string][]byte{
								"username": []byte(testUsername),
								"password": []byte(testPassword),
							}
							return nil
						}
						return errBoom
					},
				},
				release: &namespacedv1beta1.Release{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-release",
						Namespace: testNamespace,
					},
					Spec: namespacedv1beta1.ReleaseSpec{
						ForProvider: namespacedv1beta1.ReleaseParameters{
							Chart: namespacedv1beta1.ChartSpec{
								Repository: testChartRepo,
								Name:       testChartName,
								Version:    testChartVer,
								PullSecretRef: xpv2.LocalSecretReference{
									Name: testSecretName,
								},
							},
						},
					},
				},
			},
			want: want{
				creds: &helmClient.RepoCreds{
					Username: testUsername,
					Password: testPassword,
				},
				err: nil,
			},
		},
		"SecretNotFound": {
			args: args{
				kube: &test.MockClient{
					MockGet: func(ctx context.Context, key client.ObjectKey, obj client.Object) error {
						return kerrors.NewNotFound(schema.GroupResource{Group: corev1.GroupName}, testSecretName)
					},
				},
				release: &namespacedv1beta1.Release{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-release",
						Namespace: testNamespace,
					},
					Spec: namespacedv1beta1.ReleaseSpec{
						ForProvider: namespacedv1beta1.ReleaseParameters{
							Chart: namespacedv1beta1.ChartSpec{
								Repository: testChartRepo,
								Name:       testChartName,
								Version:    testChartVer,
								PullSecretRef: xpv2.LocalSecretReference{
									Name: testSecretName,
								},
							},
						},
					},
				},
			},
			want: want{
				creds: nil,
				err:   errors.Wrap(kerrors.NewNotFound(schema.GroupResource{Group: corev1.GroupName}, testSecretName), errFailedToGetSecret),
			},
		},
		"SecretMissingCredentials": {
			args: args{
				kube: &test.MockClient{
					MockGet: func(ctx context.Context, key client.ObjectKey, obj client.Object) error {
						if s, ok := obj.(*corev1.Secret); ok && key.Name == testSecretName {
							s.Data = map[string][]byte{
								"somekey": []byte("somevalue"),
							}
							return nil
						}
						return errBoom
					},
				},
				release: &namespacedv1beta1.Release{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-release",
						Namespace: testNamespace,
					},
					Spec: namespacedv1beta1.ReleaseSpec{
						ForProvider: namespacedv1beta1.ReleaseParameters{
							Chart: namespacedv1beta1.ChartSpec{
								Repository: testChartRepo,
								Name:       testChartName,
								Version:    testChartVer,
								PullSecretRef: xpv2.LocalSecretReference{
									Name: testSecretName,
								},
							},
						},
					},
				},
			},
			want: want{
				creds: nil,
				err:   errors.New("secret must contain 'username' and 'password' keys"),
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			resolver := NewResolver(tc.args.kube)
			got, err := resolver.ResolveNamespaced(context.Background(), tc.args.release)

			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("ResolveNamespaced() error: -want, +got:\n%s", diff)
			}

			if diff := cmp.Diff(tc.want.creds, got); diff != "" {
				t.Errorf("ResolveNamespaced() creds: -want, +got:\n%s", diff)
			}
		})
	}
}

func TestNormalizeRegistryURL(t *testing.T) {
	cases := map[string]struct {
		input string
		want  string
	}{
		"OCI URL": {
			input: "oci://registry.example.com/charts",
			want:  "registry.example.com/charts",
		},
		"OCI URL with trailing slash": {
			input: "oci://registry.example.com/charts/",
			want:  "registry.example.com/charts",
		},
		"OCI URL with digest": {
			input: "oci://ghcr.io/stefanprodan/charts/podinfo@sha256:c56f4d760bc9da702f231f37fcec89c66b0993f0cb91446f86d014b133c6693f",
			want:  "ghcr.io/stefanprodan/charts/podinfo",
		},
		"OCI URL with version": {
			input: "oci://registry.example.com/charts/mychart:1.2.3",
			want:  "registry.example.com/charts/mychart",
		},
		"OCI URL with version and digest": {
			input: "oci://registry.example.com/charts/mychart:1.2.3@sha256:abcd1234",
			want:  "registry.example.com/charts/mychart",
		},
		"HTTPS URL": {
			input: "https://registry.example.com/charts",
			want:  "registry.example.com/charts",
		},
		"HTTP URL": {
			input: "http://registry.example.com/charts",
			want:  "registry.example.com/charts",
		},
		"URL with port": {
			input: "oci://registry.example.com:5000/charts",
			want:  "registry.example.com:5000/charts",
		},
		"URL with port and digest": {
			input: "oci://registry.example.com:5000/charts/mychart@sha256:abcd1234",
			want:  "registry.example.com:5000/charts/mychart",
		},
		"URL with port and version": {
			input: "oci://registry.example.com:5000/charts/mychart:1.2.3",
			want:  "registry.example.com:5000/charts/mychart",
		},
		"Plain URL": {
			input: "registry.example.com/charts",
			want:  "registry.example.com/charts",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := normalizeRegistryURL(tc.input)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("normalizeRegistryURL() -want, +got:\n%s", diff)
			}
		})
	}
}

func TestResolveCluster(t *testing.T) {
	type args struct {
		kube    client.Client
		release *clusterv1beta1.Release
	}
	type want struct {
		creds *helmClient.RepoCreds
		err   error
	}

	cases := map[string]struct {
		args args
		want want
	}{
		"NoSecretUsesDefaultKeychain": {
			args: args{
				kube: &test.MockClient{},
				release: &clusterv1beta1.Release{
					ObjectMeta: metav1.ObjectMeta{
						Name: "test-release",
					},
					Spec: clusterv1beta1.ReleaseSpec{
						ClusterManagedResourceSpec: xpv2.ClusterManagedResourceSpec{},
						ForProvider: clusterv1beta1.ReleaseParameters{
							Chart: clusterv1beta1.ChartSpec{
								Repository: testChartRepo,
								Name:       testChartName,
								Version:    testChartVer,
							},
						},
					},
				},
			},
			want: want{
				creds: &helmClient.RepoCreds{},
				err:   nil,
			},
		},
		"UsernamePasswordSecret": {
			args: args{
				kube: &test.MockClient{
					MockGet: func(ctx context.Context, key client.ObjectKey, obj client.Object) error {
						if s, ok := obj.(*corev1.Secret); ok && key.Name == testSecretName {
							s.Data = map[string][]byte{
								"username": []byte(testUsername),
								"password": []byte(testPassword),
							}
							return nil
						}
						return errBoom
					},
				},
				release: &clusterv1beta1.Release{
					ObjectMeta: metav1.ObjectMeta{
						Name: "test-release",
					},
					Spec: clusterv1beta1.ReleaseSpec{
						ClusterManagedResourceSpec: xpv2.ClusterManagedResourceSpec{},
						ForProvider: clusterv1beta1.ReleaseParameters{
							Chart: clusterv1beta1.ChartSpec{
								Repository: testChartRepo,
								Name:       testChartName,
								Version:    testChartVer,
								PullSecretRef: xpv2.SecretReference{
									Name:      testSecretName,
									Namespace: testNamespace,
								},
							},
						},
					},
				},
			},
			want: want{
				creds: &helmClient.RepoCreds{
					Username: testUsername,
					Password: testPassword,
				},
				err: nil,
			},
		},
		"MissingNamespaceInSecretRef": {
			args: args{
				kube: &test.MockClient{},
				release: &clusterv1beta1.Release{
					ObjectMeta: metav1.ObjectMeta{
						Name: "test-release",
					},
					Spec: clusterv1beta1.ReleaseSpec{
						ClusterManagedResourceSpec: xpv2.ClusterManagedResourceSpec{},
						ForProvider: clusterv1beta1.ReleaseParameters{
							Chart: clusterv1beta1.ChartSpec{
								Repository: testChartRepo,
								Name:       testChartName,
								Version:    testChartVer,
								PullSecretRef: xpv2.SecretReference{
									Name: testSecretName,
									// Namespace missing
								},
							},
						},
					},
				},
			},
			want: want{
				creds: nil,
				err:   errors.New("namespace required in PullSecretRef for cluster-scoped Release"),
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			resolver := NewResolver(tc.args.kube)
			got, err := resolver.ResolveCluster(context.Background(), tc.args.release)

			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("ResolveCluster() error: -want, +got:\n%s", diff)
			}

			if diff := cmp.Diff(tc.want.creds, got); diff != "" {
				t.Errorf("ResolveCluster() creds: -want, +got:\n%s", diff)
			}
		})
	}
}

func TestKeychainScope(t *testing.T) {
	cases := map[string]struct {
		url        string
		repository string
		chartName  string
		want       string
	}{
		"URLWinsOverRepository": {
			url:        "oci://pull.example.com/charts/mychart",
			repository: "oci://stale.example.com/charts",
			chartName:  "mychart",
			want:       "oci://pull.example.com/charts/mychart",
		},
		"URLAloneIsNotSuffixedWithName": {
			url:       "oci://pull.example.com/charts/mychart:1.2.3",
			chartName: "other-name",
			want:      "oci://pull.example.com/charts/mychart:1.2.3",
		},
		"RepositoryJoinedWithName": {
			repository: "oci://registry.example.com/charts",
			chartName:  "mychart",
			want:       "oci://registry.example.com/charts/mychart",
		},
		"RepositoryTrailingSlashTrimmed": {
			repository: "oci://registry.example.com/charts/",
			chartName:  "mychart",
			want:       "oci://registry.example.com/charts/mychart",
		},
		"RepositoryAlreadyEndsWithName": {
			repository: "oci://registry.example.com/charts/mychart",
			chartName:  "mychart",
			want:       "oci://registry.example.com/charts/mychart",
		},
		"RepositoryWithoutName": {
			repository: "oci://registry.example.com/charts",
			want:       "oci://registry.example.com/charts",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := keychainScope(tc.url, tc.repository, tc.chartName)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("keychainScope() -want, +got:\n%s", diff)
			}
		})
	}
}

type mockCredHelper struct {
	username string
	secret   string
	err      error
}

func (m mockCredHelper) Get(_ string) (string, string, error) {
	return m.username, m.secret, m.err
}

type mockKeychain struct {
	auth authn.Authenticator
	err  error
}

func (m mockKeychain) Resolve(_ authn.Resource) (authn.Authenticator, error) {
	return m.auth, m.err
}

func TestResolveCredentialsFromKeychain(t *testing.T) {
	ref, err := parseRegistryReference("oci://example.azurecr.io/helm/private/my-chart")
	if err != nil {
		t.Fatalf("parseRegistryReference(): unexpected error: %v", err)
	}

	cases := map[string]struct {
		keychain authn.Keychain
		want     *helmClient.RepoCreds
	}{
		"DockerHelperIdentityToken": {
			// Mirrors docker-credential-acr-env returning username "<token>" and an ACR refresh token.
			keychain: authn.NewKeychainFromHelper(mockCredHelper{
				username: "<token>",
				secret:   "acr-refresh-token",
			}),
			want: &helmClient.RepoCreds{
				Username:      "<token>",
				IdentityToken: "acr-refresh-token",
			},
		},
		"AuthConfigIdentityTokenOnly": {
			keychain: mockKeychain{
				auth: authn.FromConfig(authn.AuthConfig{
					IdentityToken: "docker-config-identity-token",
				}),
			},
			want: &helmClient.RepoCreds{
				IdentityToken: "docker-config-identity-token",
			},
		},
		"UsernameAndPassword": {
			keychain: authn.NewKeychainFromHelper(mockCredHelper{
				username: testUsername,
				secret:   testPassword,
			}),
			want: &helmClient.RepoCreds{
				Username: testUsername,
				Password: testPassword,
			},
		},
		"Anonymous": {
			keychain: mockKeychain{
				auth: authn.Anonymous,
			},
			want: &helmClient.RepoCreds{},
		},
		"ResolveErrorReturnsEmptyCreds": {
			keychain: mockKeychain{
				err: errBoom,
			},
			want: &helmClient.RepoCreds{},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			resolver := NewResolver(&test.MockClient{})
			got, err := resolver.resolveCredentialsFromKeychain(context.Background(), tc.keychain, ref.Context())
			if err != nil {
				t.Fatalf("resolveCredentialsFromKeychain(): unexpected error: %v", err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("resolveCredentialsFromKeychain(): -want, +got:\n%s", diff)
			}
		})
	}
}
