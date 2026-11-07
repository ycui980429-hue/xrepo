package service

import (
	"strconv"
	"sync"
	"time"
)

// VMAgent VM 引擎的注册信息。
type VMAgent struct {
	// Ip VM 的 IP 地址。
	Ip string
	// Port VM 内引擎端口。
	Port int
	// EnginePid 引擎进程号。
	EnginePid int
	// RegisteredAt 注册时间。
	RegisteredAt time.Time
	// BaseURL VM 引擎的基础地址。
	BaseURL string
}

// VMAgentRegistry VM 引擎注册表。
//
// 场景：macOS 内嵌虚拟机内的引擎启动后向宿主机回连注册。
// 注册表只保留最新一条（单 VM 模型，与 Docker Desktop 一致）；
// 多 VM 是后续演进方向。
type VMAgentRegistry struct {
	// mu 保护并发访问。
	mu sync.RWMutex
	// agent 最新注册的 agent。
	agent *VMAgent
}

// NewVMAgentRegistry 创建注册表。
func NewVMAgentRegistry() *VMAgentRegistry {
	return &VMAgentRegistry{}
}

// Register 注册或更新 VM 引擎信息。
func (r *VMAgentRegistry) Register(ip string, port, enginePid int) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.agent = &VMAgent{
		Ip:           ip,
		Port:         port,
		EnginePid:    enginePid,
		RegisteredAt: time.Now(),
		BaseURL:      "http://" + ip + ":" + strconv.Itoa(port),
	}
}

// Latest 返回最新的 VM 引擎信息，不存在时返回 nil。
func (r *VMAgentRegistry) Latest() *VMAgent {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.agent
}
