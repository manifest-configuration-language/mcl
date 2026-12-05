package dependency

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/manifest-configuration-language/mcl/internal/content"
	"github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

func newMockOCIRegistryServer(t *testing.T, chartArchive []byte, expectedUser, expectedPassword, bearerToken string) *httptest.Server {
	t.Helper()

	layerDigest := digest.FromBytes(chartArchive)
	manifest := v1.Manifest{
		MediaType: v1.MediaTypeImageManifest,
		Config: v1.Descriptor{
			MediaType: "application/vnd.cncf.helm.config.v1+json",
			Digest:    digest.FromBytes([]byte("{}")),
			Size:      2,
		},
		Layers: []v1.Descriptor{
			{
				MediaType: helmChartLayerMediaType,
				Digest:    layerDigest,
				Size:      int64(len(chartArchive)),
			},
		},
	}
	manifest.SchemaVersion = 2
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	manifestDigest := digest.FromBytes(manifestBytes)

	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/token":
			user, pass, ok := request.BasicAuth()
			if !ok || user != expectedUser || pass != expectedPassword {
				writer.WriteHeader(http.StatusUnauthorized)

				return
			}
			writer.Header().Set("Content-Type", "application/json")
			if err := json.MarshalWrite(writer, map[string]string{"token": bearerToken}); err != nil {
				t.Errorf("encode token response: %v", err)
			}

			return
		case "/v2/":
			if request.Header.Get("Authorization") != "Bearer "+bearerToken {
				writer.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token",service="mcl-test"`, server.URL))
				writer.WriteHeader(http.StatusUnauthorized)

				return
			}
			writer.WriteHeader(http.StatusOK)

			return
		case "/v2/charts/app/manifests/1.2.3", "/v2/charts/app/manifests/" + manifestDigest.String():
			if request.Header.Get("Authorization") != "Bearer "+bearerToken {
				writer.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token",service="mcl-test"`, server.URL))
				writer.WriteHeader(http.StatusUnauthorized)

				return
			}
			writer.Header().Set("Content-Type", v1.MediaTypeImageManifest)
			writer.Header().Set("Docker-Content-Digest", manifestDigest.String())
			_, _ = writer.Write(manifestBytes)

			return
		case "/v2/charts/app/blobs/" + layerDigest.String():
			if request.Header.Get("Authorization") != "Bearer "+bearerToken {
				writer.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token",service="mcl-test"`, server.URL))
				writer.WriteHeader(http.StatusUnauthorized)

				return
			}
			writer.Header().Set("Content-Type", helmChartLayerMediaType)
			_, _ = writer.Write(chartArchive)

			return
		default:
			http.NotFound(writer, request)
		}
	}))
	t.Cleanup(server.Close)

	return server
}

func TestFetchOCIChartWithCredentialProvider(t *testing.T) {
	t.Parallel()

	const (
		expectedUser     = "oci-robot"
		expectedPassword = "oci-secret-password-999"
		bearerToken      = "oci-issued-bearer-token-xyz"
	)
	chartArchive := []byte("chart-tar-gz-payload")
	server := newMockOCIRegistryServer(t, chartArchive, expectedUser, expectedPassword, bearerToken)
	parsedURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	source := "oci://" + parsedURL.Host + "/charts/app"

	t.Run("authenticated success with username and password", func(t *testing.T) {
		t.Parallel()
		provider := func(_ context.Context, registryHost string) (OCICredentials, error) {
			if registryHost != parsedURL.Host {
				t.Fatalf("registryHost = %q, want %q", registryHost, parsedURL.Host)
			}

			return OCICredentials{Username: expectedUser, Password: expectedPassword}, nil
		}
		got, lockMeta, err := fetchOCIChartWithCredentialsAndTransport(t.Context(), source, "1.2.3", provider, server.Client().Transport)
		if err != nil {
			t.Fatalf("fetchOCIChartWithCredentialsAndTransport() error = %v", err)
		}
		if string(got) != string(chartArchive) {
			t.Fatalf("fetched chart = %q, want %q", got, chartArchive)
		}
		if lockMeta.ArchiveDigest != content.SHA256(chartArchive) {
			t.Fatalf("ArchiveDigest = %q, want %q", lockMeta.ArchiveDigest, content.SHA256(chartArchive))
		}
	})

	t.Run("authenticated success with access token", func(t *testing.T) {
		t.Parallel()
		provider := func(context.Context, string) (OCICredentials, error) {
			return OCICredentials{AccessToken: bearerToken}, nil
		}
		got, _, err := fetchOCIChartWithCredentialsAndTransport(t.Context(), source, "1.2.3", provider, server.Client().Transport)
		if err != nil {
			t.Fatalf("fetchOCIChartWithCredentialsAndTransport() error = %v", err)
		}
		if string(got) != string(chartArchive) {
			t.Fatalf("fetched chart = %q, want %q", got, chartArchive)
		}
	})

	t.Run("unauthenticated failure does not leak credentials", func(t *testing.T) {
		t.Parallel()
		provider := func(context.Context, string) (OCICredentials, error) {
			return OCICredentials{Username: expectedUser, Password: "wrong-secret-password"}, nil
		}
		_, _, err := fetchOCIChartWithCredentialsAndTransport(t.Context(), source, "1.2.3", provider, server.Client().Transport)
		if err == nil {
			t.Fatal("fetchOCIChartWithCredentialsAndTransport() succeeded with invalid credentials")
		}
		for _, secret := range []string{"wrong-secret-password", expectedPassword, bearerToken, "Basic ", "Bearer "} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("OCI error leaked sensitive string %q: %v", secret, err)
			}
		}
	})
}

func TestFetchOCIChartWithDockerAndHelmConfigFiles(t *testing.T) {
	const (
		expectedUser  = "config-user"
		testAuthValue = "config-value-777"
		testBearer    = "config-value-abc"
	)
	chartArchive := []byte("helm-config-chart-archive")
	server := newMockOCIRegistryServer(t, chartArchive, expectedUser, testAuthValue, testBearer)
	parsedURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	source := "oci://" + parsedURL.Host + "/charts/app"

	encodedAuth := base64.StdEncoding.EncodeToString([]byte(expectedUser + ":" + testAuthValue))
	configContent, err := json.Marshal(map[string]any{
		"auths": map[string]any{
			parsedURL.Host: map[string]string{
				"auth": encodedAuth,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("HELM_REGISTRY_CONFIG provides credentials", func(t *testing.T) {
		tempDir := t.TempDir()
		helmConfigPath := filepath.Join(tempDir, "registry.json")
		if err := os.WriteFile(helmConfigPath, configContent, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HELM_REGISTRY_CONFIG", helmConfigPath)
		t.Setenv("DOCKER_CONFIG", filepath.Join(tempDir, "empty-docker"))

		got, _, err := fetchOCIChartWithCredentialsAndTransport(t.Context(), source, "1.2.3", nil, server.Client().Transport)
		if err != nil {
			t.Fatalf("fetchOCIChartWithCredentialsAndTransport() with HELM_REGISTRY_CONFIG error = %v", err)
		}
		if string(got) != string(chartArchive) {
			t.Fatalf("fetched chart = %q, want %q", got, chartArchive)
		}
	})

	t.Run("DOCKER_CONFIG provides credentials", func(t *testing.T) {
		dockerDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dockerDir, "config.json"), configContent, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HELM_REGISTRY_CONFIG", "")
		t.Setenv("DOCKER_CONFIG", dockerDir)

		got, _, err := fetchOCIChartWithCredentialsAndTransport(t.Context(), source, "1.2.3", nil, server.Client().Transport)
		if err != nil {
			t.Fatalf("fetchOCIChartWithCredentialsAndTransport() with DOCKER_CONFIG error = %v", err)
		}
		if string(got) != string(chartArchive) {
			t.Fatalf("fetched chart = %q, want %q", got, chartArchive)
		}
	})

	t.Run("missing registry config fails cleanly without auth", func(t *testing.T) {
		emptyDir := t.TempDir()
		t.Setenv("HELM_REGISTRY_CONFIG", "")
		t.Setenv("DOCKER_CONFIG", emptyDir)

		_, _, err := fetchOCIChartWithCredentialsAndTransport(t.Context(), source, "1.2.3", nil, server.Client().Transport)
		if err == nil {
			t.Fatal("fetchOCIChartWithCredentialsAndTransport() succeeded without credentials")
		}
	})
}

func TestFetchRemoteWithHTTPCredentialProvider(t *testing.T) {
	t.Parallel()

	const (
		basicUser   = "helm-user"
		basicPass   = "helm-secret-pass-555"
		bearerToken = "private-https-bearer-token-444"
		payload     = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: private\n"
	)

	redirectTarget := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if authHeader := request.Header.Get("Authorization"); authHeader != "" {
			http.Error(writer, "unexpected forwarded Authorization", http.StatusForbidden)

			return
		}
		_, _ = writer.Write([]byte(payload))
	}))
	t.Cleanup(redirectTarget.Close)

	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/basic/manifest.yaml":
			user, pass, ok := request.BasicAuth()
			if !ok || user != basicUser || pass != basicPass {
				writer.WriteHeader(http.StatusUnauthorized)

				return
			}
			_, _ = writer.Write([]byte(payload))
		case "/bearer/manifest.yaml":
			if request.Header.Get("Authorization") != "Bearer "+bearerToken {
				writer.WriteHeader(http.StatusUnauthorized)

				return
			}
			_, _ = writer.Write([]byte(payload))
		case "/redirect/manifest.yaml":
			if request.Header.Get("Authorization") != "Bearer "+bearerToken {
				writer.WriteHeader(http.StatusUnauthorized)

				return
			}
			http.Redirect(writer, request, redirectTarget.URL+"/final.yaml", http.StatusFound)
		default:
			http.NotFound(writer, request)
		}
	}))
	t.Cleanup(server.Close)

	combinedTransport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host == strings.TrimPrefix(redirectTarget.URL, "https://") {
			return redirectTarget.Client().Transport.RoundTrip(request)
		}

		return server.Client().Transport.RoundTrip(request)
	})

	t.Run("Basic auth succeeds", func(t *testing.T) {
		t.Parallel()
		provider := func(_ context.Context, source string) (HTTPCredentials, error) {
			if source != server.URL+"/basic/manifest.yaml" {
				t.Fatalf("source = %q, want %q", source, server.URL+"/basic/manifest.yaml")
			}

			return HTTPCredentials{Username: basicUser, Password: basicPass}, nil
		}
		got, err := fetchRemoteWithCredentialsAndTransport(t.Context(), server.URL+"/basic/manifest.yaml", "manifest", provider, combinedTransport)
		if err != nil {
			t.Fatalf("fetchRemoteWithCredentialsAndTransport() error = %v", err)
		}
		if string(got) != payload {
			t.Fatalf("fetched payload = %q, want %q", got, payload)
		}
	})

	t.Run("Bearer auth succeeds", func(t *testing.T) {
		t.Parallel()
		provider := func(context.Context, string) (HTTPCredentials, error) {
			return HTTPCredentials{BearerToken: bearerToken}, nil
		}
		got, err := fetchRemoteWithCredentialsAndTransport(t.Context(), server.URL+"/bearer/manifest.yaml", "manifest", provider, combinedTransport)
		if err != nil {
			t.Fatalf("fetchRemoteWithCredentialsAndTransport() error = %v", err)
		}
		if string(got) != payload {
			t.Fatalf("fetched payload = %q, want %q", got, payload)
		}
	})

	t.Run("cross-host redirect strips Authorization header", func(t *testing.T) {
		t.Parallel()
		provider := func(context.Context, string) (HTTPCredentials, error) {
			return HTTPCredentials{BearerToken: bearerToken}, nil
		}
		got, err := fetchRemoteWithCredentialsAndTransport(t.Context(), server.URL+"/redirect/manifest.yaml", "manifest", provider, combinedTransport)
		if err != nil {
			t.Fatalf("fetchRemoteWithCredentialsAndTransport() error = %v", err)
		}
		if string(got) != payload {
			t.Fatalf("fetched payload = %q, want %q", got, payload)
		}
	})

	t.Run("unauthenticated failure does not leak credentials", func(t *testing.T) {
		t.Parallel()
		provider := func(context.Context, string) (HTTPCredentials, error) {
			return HTTPCredentials{BearerToken: "wrong-bearer-secret"}, nil
		}
		_, err := fetchRemoteWithCredentialsAndTransport(t.Context(), server.URL+"/bearer/manifest.yaml", "manifest", provider, combinedTransport)
		if err == nil {
			t.Fatal("fetchRemoteWithCredentialsAndTransport() succeeded with invalid bearer token")
		}
		for _, secret := range []string{"wrong-bearer-secret", bearerToken, basicPass, "Bearer ", "Basic "} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("HTTPS fetch error leaked sensitive string %q: %v", secret, err)
			}
		}
	})
}
