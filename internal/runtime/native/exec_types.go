package native

// exec 阶段的参数（JSON 编码后随 argv 传递）。
type execSpec struct {
	// Command 要执行的命令（argv 形式）。
	Command []string `json:"command"`
	// WorkDir 工作目录（容器内路径）。
	WorkDir string `json:"workdir,omitempty"`
	// User "uid[:gid]"（可选）。
	User string `json:"user,omitempty"`
	// Env 额外环境变量。
	Env []string `json:"env,omitempty"`
	// NsFds 容器 namespace 的 fd（ExtraFiles 传入，固定顺序）。
	NsFds execNsFds `json:"nsFds"`
}

// execNsFds namespace fd 编号（父进程 ExtraFiles 从 3 起分配）。
type execNsFds struct {
	// PidFd 容器 pid namespace 的 fd。
	PidFd int `json:"pidFd"`
	// NetFd 容器 net namespace 的 fd。
	NetFd int `json:"netFd"`
	// IpcFd 容器 ipc namespace 的 fd。
	IpcFd int `json:"ipcFd"`
	// UtsFd 容器 uts namespace 的 fd。
	UtsFd int `json:"utsFd"`
}

