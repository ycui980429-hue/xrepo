package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ListContainers 列出容器，all 为真时含已停止容器。
//
// 说明：列表接口返回的字段较少，端口映射与资源限制需逐个 inspect 才能拿到。
// 为避免 N+1 请求导致列表变慢，这里只取列表接口已有字段，
// 资源限制由服务层的部署记录补齐（见 service 层的合并逻辑）。
func (d *DockerDriver) ListContainers(ctx context.Context, all bool) ([]*ContainerInfo, error) {
	query := url.Values{}
	if all {
		query.Set("all", "1")
	}

	response, err := d.request(ctx, http.MethodGet, "/containers/json", query, nil, 0)
	if err != nil {
		if isConnectionError(err) {
			return nil, fmt.Errorf("%w: %v", ErrNotAvailable, err)
		}
		return nil, fmt.Errorf("列出容器失败: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		return nil, apiError(response.StatusCode, readErrorBody(response))
	}

	var payload []struct {
		Id      string            `json:"Id"`
		Names   []string          `json:"Names"`
		Image   string            `json:"Image"`
		ImageId string            `json:"ImageID"`
		State   string            `json:"State"`
		Status  string            `json:"Status"`
		Created int64             `json:"Created"`
		Labels  map[string]string `json:"Labels"`
		Ports   []struct {
			Ip          string `json:"IP"`
			PrivatePort int    `json:"PrivatePort"`
			PublicPort  int    `json:"PublicPort"`
			Type        string `json:"Type"`
		} `json:"Ports"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("解析容器列表失败: %w", err)
	}

	containers := make([]*ContainerInfo, 0, len(payload))
	for _, item := range payload {
		info := &ContainerInfo{
			Id:      item.Id,
			Image:   item.Image,
			ImageId: item.ImageId,
			State:   item.State,
			Status:  item.Status,
			Labels:  item.Labels,
		}
		if len(item.Names) > 0 {
			info.Name = strings.TrimPrefix(item.Names[0], "/")
		}
		if item.Created > 0 {
			info.CreatedAt = time.Unix(item.Created, 0).UTC()
		}
		for _, port := range item.Ports {
			info.Ports = append(info.Ports, PortBinding{
				ContainerPort: port.PrivatePort,
				HostPort:      port.PublicPort,
				Protocol:      port.Type,
				HostIp:        port.Ip,
			})
		}
		containers = append(containers, info)
	}
	return containers, nil
}

// ContainerLogs 读取容器日志。
//
// 说明：未分配 TTY 时 Engine 在每行前插入 8 字节流头（stdout/stderr 复用），
// 这里统一剥离，输出纯净文本，便于 CLI 直接展示。
func (d *DockerDriver) ContainerLogs(ctx context.Context, id string, options LogOptions) ([]byte, error) {
	query := url.Values{}
	query.Set("stdout", "1")
	query.Set("stderr", "1")
	query.Set("tail", strconv.Itoa(options.Tail))
	if options.Timestamps {
		query.Set("timestamps", "1")
	}

	response, err := d.request(ctx, http.MethodGet,
		"/containers/"+url.PathEscape(id)+"/logs", query, nil, 30*time.Second)
	if err != nil {
		if isConnectionError(err) {
			return nil, fmt.Errorf("%w: %v", ErrNotAvailable, err)
		}
		return nil, fmt.Errorf("读取容器日志失败: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		if response.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		return nil, apiError(response.StatusCode, readErrorBody(response))
	}

	// 限制单次读取体积，避免超大日志打满内存。
	raw, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("读取日志内容失败: %w", err)
	}

	// TTY 容器直接返回原始输出，不含流头。
	if response.Header.Get("Content-Type") == "application/vnd.docker.raw-stream" {
		return raw, nil
	}
	return stripDockerStreamHeaders(raw), nil
}

// stripDockerStreamHeaders 剥离 Docker 多路复用流的 8 字节帧头。
//
// 帧格式：[streamType(1B)][padding(3B)][size(4B, big-endian)][payload]
//
// 关于换行：payload 由应用写入，通常自带 "\n"；但某些应用（或测试桩）
// 写出的帧不带换行，直接拼接会导致多行日志粘连成一行。因此当相邻两帧
// 之间缺少换行时补一个，保证输出始终可逐行阅读。
func stripDockerStreamHeaders(raw []byte) []byte {
	if len(raw) < 8 {
		return raw
	}

	// 首个字节必须是 0(stdin)/1(stdout)/2(stderr) 才是合法帧头。
	if raw[0] > 2 {
		return raw
	}

	output := make([]byte, 0, len(raw))
	offset := 0
	for offset+8 <= len(raw) {
		streamType := raw[offset]
		if streamType > 2 {
			// 遇到非帧数据，说明后续是原始内容，直接拼接剩余部分。
			output = append(output, raw[offset:]...)
			return output
		}
		size := int(raw[offset+4])<<24 | int(raw[offset+5])<<16 |
			int(raw[offset+6])<<8 | int(raw[offset+7])
		offset += 8
		if size < 0 || offset+size > len(raw) {
			output = append(output, raw[offset-8:]...)
			return output
		}
		payload := raw[offset : offset+size]

		// 补换行：上一帧结尾不是换行且当前帧有内容时插入分隔符。
		if len(output) > 0 && output[len(output)-1] != '\n' && len(payload) > 0 {
			output = append(output, '\n')
		}
		output = append(output, payload...)
		offset += size
	}
	if offset < len(raw) {
		output = append(output, raw[offset:]...)
	}
	return output
}

// Stats 读取容器一次性资源占用快照。
//
// 说明：Engine 的 /stats 默认是流式接口（持续推送），
// 传 stream=false 获取单次快照，避免长连接占用。
func (d *DockerDriver) Stats(ctx context.Context, id string) (*ContainerStats, error) {
	query := url.Values{}
	query.Set("stream", "false")
	query.Set("one-shot", "true")

	response, err := d.request(ctx, http.MethodGet,
		"/containers/"+url.PathEscape(id)+"/stats", query, nil, 15*time.Second)
	if err != nil {
		if isConnectionError(err) {
			return nil, fmt.Errorf("%w: %v", ErrNotAvailable, err)
		}
		return nil, fmt.Errorf("读取容器统计失败: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		if response.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		return nil, apiError(response.StatusCode, readErrorBody(response))
	}

	var payload struct {
		CpuStats struct {
			CpuUsage struct {
				TotalUsage  uint64   `json:"total_usage"`
				PercpuUsage []uint64 `json:"percpu_usage"`
			} `json:"cpu_usage"`
			SystemCpuUsage uint64 `json:"system_cpu_usage"`
			OnlineCpus     int    `json:"online_cpus"`
		} `json:"cpu_stats"`
		PreCpuStats struct {
			CpuUsage struct {
				TotalUsage uint64 `json:"total_usage"`
			} `json:"cpu_usage"`
			SystemCpuUsage uint64 `json:"system_cpu_usage"`
		} `json:"precpu_stats"`
		MemoryStats struct {
			Usage uint64            `json:"usage"`
			Limit uint64            `json:"limit"`
			Stats map[string]uint64 `json:"stats"`
		} `json:"memory_stats"`
		Networks map[string]struct {
			RxBytes uint64 `json:"rx_bytes"`
			TxBytes uint64 `json:"tx_bytes"`
		} `json:"networks"`
		BlkioStats struct {
			IoServiceBytesRecursive []struct {
				Op    string `json:"op"`
				Value uint64 `json:"value"`
			} `json:"io_service_bytes_recursive"`
		} `json:"blkio_stats"`
		PidsStats struct {
			Current uint64 `json:"current"`
		} `json:"pids_stats"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("解析容器统计失败: %w", err)
	}

	stats := &ContainerStats{
		Pids: int64(payload.PidsStats.Current),
	}

	// CPU 使用率：Δcontainer / Δsystem × 核数 × 100。
	cpuDelta := float64(payload.CpuStats.CpuUsage.TotalUsage) -
		float64(payload.PreCpuStats.CpuUsage.TotalUsage)
	systemDelta := float64(payload.CpuStats.SystemCpuUsage) -
		float64(payload.PreCpuStats.SystemCpuUsage)
	if systemDelta > 0 && cpuDelta >= 0 {
		onlineCpus := payload.CpuStats.OnlineCpus
		if onlineCpus <= 0 {
			onlineCpus = len(payload.CpuStats.CpuUsage.PercpuUsage)
		}
		if onlineCpus <= 0 {
			onlineCpus = 1
		}
		stats.CpuPercent = cpuDelta / systemDelta * float64(onlineCpus) * 100
	}

	// 内存：扣除 page cache，否则统计值会远高于实际使用。
	usage := payload.MemoryStats.Usage
	if cache, ok := payload.MemoryStats.Stats["inactive_file"]; ok && cache < usage {
		usage -= cache
	}
	stats.MemoryUsageBytes = int64(usage)
	stats.MemoryLimitBytes = int64(payload.MemoryStats.Limit)
	if stats.MemoryLimitBytes > 0 {
		stats.MemoryPercent = float64(usage) / float64(stats.MemoryLimitBytes) * 100
	}

	// 网络：多网卡累加。
	for _, network := range payload.Networks {
		stats.NetworkRxBytes += int64(network.RxBytes)
		stats.NetworkTxBytes += int64(network.TxBytes)
	}

	// 块设备：按 op 区分读写。
	for _, entry := range payload.BlkioStats.IoServiceBytesRecursive {
		switch strings.ToLower(entry.Op) {
		case "read":
			stats.BlockReadBytes += int64(entry.Value)
		case "write":
			stats.BlockWriteBytes += int64(entry.Value)
		}
	}
	return stats, nil
}
