//go:build !linux

package native

import "fmt"

// setupContainerNetwork 非 Linux 平台不支持 bridge 网络。
func setupContainerNetwork(pid int, containerId, containerIp string) error {
	return fmt.Errorf("bridge 网络仅支持 Linux")
}

// teardownContainerNetwork 非 Linux 平台为空操作。
func teardownContainerNetwork(containerId string) {}

// allocateContainerIP 非 Linux 平台返回错误。
func allocateContainerIP(containerId string) (string, error) {
	return "", fmt.Errorf("bridge 网络仅支持 Linux")
}

// ensureBridgeNetwork 非 Linux 平台返回错误。
func ensureBridgeNetwork() error {
	return fmt.Errorf("bridge 网络仅支持 Linux")
}

// portForward 非 Linux 平台返回错误。
func portForward(containerIp string, hostPort, containerPort int) error {
	return fmt.Errorf("端口映射仅支持 Linux")
}

// unportForward 非 Linux 平台为空操作。
func unportForward(hostPort int) {}

// BridgeNetworkInfo 网桥信息（非 Linux 空实现）。
type BridgeNetworkInfo struct {
	Name    string
	Gateway string
	Subnet  string
}
