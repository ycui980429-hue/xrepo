package cli

// pull_progress.go 拉取进度条（对标 docker pull 输出样式）。
//
// docker pull 的输出：
//   layer-digest: Pulling from library/alpine
//   layer-digest: Downloading [======>    ]  3.2MB/3.2MB
//   layer-digest: Pull complete
//   Digest: sha256:...
//   Status: Downloaded newer image for alpine:3.19
//
// 进度条实现：每层一行，实时更新百分比与字节数。
// 使用 ANSI 转义序列覆盖上一行（\r + \033[K）。

import (
	"fmt"
	"strings"
	"sync"
)

// progressTracker 多层下载进度跟踪器。
type progressTracker struct {
	// mu 保护条目并发更新。
	mu sync.Mutex
	// layers 层摘要 → 进度状态。
	layers []*layerProgress
	// printed 已打印的行数。
	printed int
	// isTTY 是否为终端（非终端时降级为逐层完成提示）。
	isTTY bool
}

// layerProgress 单层下载进度。
type layerProgress struct {
	// digest 层摘要（短格式显示）。
	digest string
	// total 总字节数（-1 表示未知）。
	total int64
	// current 已下载字节数。
	current int64
	// done 是否完成。
	done bool
	// status 状态文本（Pulling / Downloading / Pull complete / Already exists）。
	status string
}

// newProgressTracker 创建跟踪器。
func newProgressTracker(layerCount int, isTTY bool) *progressTracker {
	return &progressTracker{
		layers: make([]*layerProgress, 0, layerCount),
		isTTY:  isTTY,
	}
}

// addLayer 注册一层。
func (p *progressTracker) addLayer(digest string, total int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	short := shortDigestBar(digest)
	p.layers = append(p.layers, &layerProgress{
		digest: short, total: total, current: 0,
		status: "Pulling",
	})
}

// update 更新某层的进度。
func (p *progressTracker) update(digest string, current, total int64, done bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	short := shortDigestBar(digest)
	for _, l := range p.layers {
		if l.digest == short {
			l.current = current
			l.total = total
			l.done = done
			if done {
				l.status = "Pull complete"
			} else {
				l.status = "Downloading"
			}
			return
		}
	}
}

// setStatus 设置某层的状态文本（Already exists 等）。
func (p *progressTracker) setStatus(digest, status string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	short := shortDigestBar(digest)
	for _, l := range p.layers {
		if l.digest == short {
			l.status = status
			l.done = true
			return
		}
	}
}

// render 输出当前进度到终端。
//
// TTY 模式：用 ANSI 转义覆盖已打印的行，实时更新。
// 非 TTY 模式：仅在每层完成时打印一行。
func (p *progressTracker) render(out *strings.Builder) {
	p.mu.Lock()
	defer p.mu.Unlock()

	var sb strings.Builder
	if p.isTTY {
		// 清除已打印的行（回到行首并向上移动）。
		if p.printed > 0 {
			sb.WriteString(fmt.Sprintf("\033[%dA\033[J", p.printed))
		}
		for _, l := range p.layers {
			sb.WriteString(renderLayerLine(l))
			sb.WriteString("\n")
		}
		p.printed = len(p.layers)
	} else {
		for _, l := range p.layers {
			if l.done && l.status == "Pull complete" {
				sb.WriteString(renderLayerLine(l))
				sb.WriteString("\n")
				l.status = "" // 只打印一次。
			}
		}
	}
	out.WriteString(sb.String())
}

// renderLayerLine 渲染单层的进度行。
func renderLayerLine(l *layerProgress) string {
	if l.status == "Already exists" || l.status == "Pull complete" {
		return fmt.Sprintf("%s: %-20s", l.digest, l.status)
	}
	if l.total <= 0 {
		return fmt.Sprintf("%s: %-20s", l.digest, l.status)
	}
	pct := float64(l.current) / float64(l.total) * 100
	barWidth := 30
	filled := int(float64(barWidth) * float64(l.current) / float64(l.total))
	bar := strings.Repeat("=", filled) + ">" + strings.Repeat(" ", barWidth-filled)
	return fmt.Sprintf("%s: %-12s %s %7s/%-7s %5.1f%%",
		l.digest, l.status, bar, humanBytesBar(l.current), humanBytesBar(l.total), pct)
}

// shortDigestBar 取摘要前 12 位（docker 样式）。
func shortDigestBar(digest string) string {
	digest = strings.TrimPrefix(digest, "sha256:")
	if len(digest) > 12 {
		return digest[:12]
	}
	return digest
}

// humanBytesBar 字节数人性化（简短格式）。
func humanBytesBar(size int64) string {
	const unit = 1024
	if size < unit {
		return fmt.Sprintf("%d B", size)
	}
	value := float64(size)
	units := []string{"KB", "MB", "GB"}
	for _, name := range units {
		value /= unit
		if value < unit {
			return fmt.Sprintf("%.1f%s", value, name)
		}
	}
	return fmt.Sprintf("%.1fTB", value/1024)
}
