package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// newFakeRuntimeServer 启动一个最小的 Docker Engine API 模拟服务，返回其地址。
//
// 说明：API 层测试关注参数解析与错误映射，容器状态的完整语义由
// service 层测试覆盖，这里只要保证端点可用、能返回合理数据。
func newFakeRuntimeServer(t *testing.T) string {
	t.Helper()

	var (
		mu         sync.Mutex
		containers = map[string]map[string]any{}
		seq        = 0
	)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.43")

		switch {
		case path == "/_ping":
			_, _ = w.Write([]byte("OK"))
		case path == "/info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ServerVersion": "24.0.7", "ApiVersion": "1.43",
				"OperatingSystem": "Kylin V10", "Architecture": "aarch64",
				"NCPU": 8, "MemTotal": int64(16777216000),
				"Driver":       "overlay2",
				"DriverStatus": [][]string{{"Backing Filesystem", "xfs"}},
			})
		case path == "/images/create":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "Downloaded"})
		case strings.HasPrefix(path, "/images/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id": "sha256:" + strings.Repeat("a", 64), "Size": 1024,
				"Created": time.Now().UTC().Format(time.RFC3339Nano),
			})
		case path == "/containers/create":
			body, _ := io.ReadAll(r.Body)
			payload := map[string]any{}
			_ = json.Unmarshal(body, &payload)

			mu.Lock()
			name := r.URL.Query().Get("name")
			for _, existing := range containers {
				if existing["name"] == name {
					mu.Unlock()
					w.WriteHeader(http.StatusConflict)
					_ = json.NewEncoder(w).Encode(map[string]string{
						"message": "Conflict. The container name is already in use",
					})
					return
				}
			}
			seq++
			id := "cid" + strconv.Itoa(2000+seq)
			image, _ := payload["Image"].(string)
			containers[id] = map[string]any{
				"name": name, "image": image, "state": "created", "payload": payload,
			}
			mu.Unlock()

			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": id})
		case path == "/containers/json":
			mu.Lock()
			items := make([]map[string]any, 0, len(containers))
			for id, container := range containers {
				items = append(items, map[string]any{
					"Id": id, "Names": []string{"/" + container["name"].(string)},
					"Image": container["image"], "State": container["state"],
					"Created": time.Now().Unix(),
				})
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(items)
		case strings.HasPrefix(path, "/containers/"):
			handleFakeContainer(w, r, strings.TrimPrefix(path, "/containers/"), containers, &mu)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server.URL
}

// handleFakeContainer 处理容器维度请求。
func handleFakeContainer(w http.ResponseWriter, r *http.Request, rest string,
	containers map[string]map[string]any, mu *sync.Mutex) {

	parts := strings.SplitN(rest, "/", 2)
	id := parts[0]
	action := ""
	if len(parts) > 1 {
		action = parts[1]
	}
	// inspect 路径为 /containers/{id}/json，归一化为无动作。
	if action == "json" {
		action = ""
	}

	mu.Lock()
	container, exists := containers[id]
	mu.Unlock()

	if !exists {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "No such container: " + id})
		return
	}

	switch action {
	case "":
		if r.Method == http.MethodDelete {
			mu.Lock()
			delete(containers, id)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		mu.Lock()
		state, _ := container["state"].(string)
		hostConfig, _ := container["payload"].(map[string]any)["HostConfig"].(map[string]any)
		image, _ := container["image"].(string)
		mu.Unlock()

		_ = json.NewEncoder(w).Encode(map[string]any{
			"Id": id, "Name": "/" + container["name"].(string),
			"Created": time.Now().UTC().Format(time.RFC3339Nano),
			"State": map[string]any{
				"Status": state, "Running": state == "running",
				"StartedAt": "0001-01-01T00:00:00Z", "FinishedAt": "0001-01-01T00:00:00Z",
			},
			"Image":           "sha256:img",
			"Config":          map[string]any{"Image": image, "Labels": map[string]any{}},
			"HostConfig":      hostConfig,
			"NetworkSettings": map[string]any{"Ports": map[string]any{}},
		})
	case "start", "restart", "unpause":
		mu.Lock()
		container["state"] = "running"
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case "stop":
		mu.Lock()
		container["state"] = "exited"
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case "pause":
		mu.Lock()
		container["state"] = "paused"
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case "logs":
		w.Header().Set("Content-Type", "application/vnd.docker.multiplexed-stream")
		line := "ready to accept connections"
		_, _ = w.Write([]byte{1, 0, 0, 0, 0, 0, 0, byte(len(line))})
		_, _ = w.Write([]byte(line))
	case "stats":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"cpu_stats": map[string]any{
				"cpu_usage":        map[string]any{"total_usage": 2000000000, "percpu_usage": []int{1, 2}},
				"system_cpu_usage": 10000000000, "online_cpus": 2,
			},
			"precpu_stats": map[string]any{
				"cpu_usage":        map[string]any{"total_usage": 1000000000},
				"system_cpu_usage": 5000000000,
			},
			"memory_stats": map[string]any{
				"usage": 104857600, "limit": 536870912,
				"stats": map[string]any{"inactive_file": 10485760},
			},
			"pids_stats": map[string]any{"current": 7},
		})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}
