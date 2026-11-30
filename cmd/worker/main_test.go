package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHealthcheckURL_PrefixesBareAddrWithLocalhost(t *testing.T) {
	require.Equal(t, "http://localhost:9090/metrics", healthcheckURL(":9090", "/metrics"))
}

func TestHealthcheckURL_KeepsExplicitHost(t *testing.T) {
	require.Equal(t, "http://worker:9090/metrics", healthcheckURL("worker:9090", "/metrics"))
}

func TestCheckHealthy_OKStatusIsHealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	require.NoError(t, checkHealthy(srv.URL))
}

func TestCheckHealthy_NonOKStatusIsUnhealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	require.Error(t, checkHealthy(srv.URL))
}

func TestCheckHealthy_UnreachableServerIsUnhealthy(t *testing.T) {
	require.Error(t, checkHealthy("http://127.0.0.1:1/metrics"))
}
