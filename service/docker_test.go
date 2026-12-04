package service

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/docker/docker/client"
	assert "github.com/stretchr/testify/require"
)

const testContainerId = "e90e34656806"

func testClient(t *testing.T, handler http.HandlerFunc) *client.Client {
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	cl, err := client.NewClientWithOpts(client.WithHost("tcp://"+strings.TrimPrefix(srv.URL, "http://")), client.WithVersion("1.44"))
	assert.NoError(t, err)
	return cl
}

func removeHandler(calls *int32, responses ...int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || !strings.HasSuffix(r.URL.Path, "/containers/"+testContainerId) {
			w.WriteHeader(http.StatusNotImplemented)
			return
		}
		n := int(atomic.AddInt32(calls, 1))
		status := responses[len(responses)-1]
		if n <= len(responses) {
			status = responses[n-1]
		}
		if status != http.StatusNoContent {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"message": "removal of container ` + testContainerId + ` is already in progress"}`))
			return
		}
		w.WriteHeader(status)
	}
}

func TestRemoveContainerRetriesOnConflict(t *testing.T) {
	var calls int32
	cl := testClient(t, removeHandler(&calls, http.StatusConflict, http.StatusConflict, http.StatusNoContent))
	removeContainer(cl, 0, testContainerId, 5*time.Second)
	assert.Equal(t, int32(3), atomic.LoadInt32(&calls))
}

func TestRemoveContainerTreatsNotFoundAsRemoved(t *testing.T) {
	var calls int32
	cl := testClient(t, removeHandler(&calls, http.StatusConflict, http.StatusNotFound))
	removeContainer(cl, 0, testContainerId, 5*time.Second)
	assert.Equal(t, int32(2), atomic.LoadInt32(&calls))
}

func TestRemoveContainerGivesUpAfterTimeout(t *testing.T) {
	var calls int32
	cl := testClient(t, removeHandler(&calls, http.StatusConflict))
	start := time.Now()
	removeContainer(cl, 0, testContainerId, 1200*time.Millisecond)
	assert.Less(t, time.Since(start), 3*time.Second)
	assert.GreaterOrEqual(t, atomic.LoadInt32(&calls), int32(2))
}

func TestStopVideoContainerRemovesEvenIfKillFails(t *testing.T) {
	var removeCalls int32
	remove := removeHandler(&removeCalls, http.StatusNoContent)
	cl := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/kill") {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		remove(w, r)
	})
	stopVideoContainer(cl, 0, testContainerId, Environment{SessionDeleteTimeout: 2 * time.Second})
	assert.Equal(t, int32(1), atomic.LoadInt32(&removeCalls))
}
