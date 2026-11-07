package vm

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
)

// cpioWriter 实现最小化的 cpio newc 格式写入器。
//
// 背景：Linux 内核 initramfs 只认 cpio newc 归档（gzip 压缩可选）。
// Go 标准库没有 cpio 写入器，而离线构建机（信创环境）可能没有 cpio
// 命令，因此在这里实现约 100 行的最小格式，保证构建零外部依赖。
//
// newc 格式：每个条目为 110 字节十六进制头 + 文件名 + 数据，
// 头与文件名按 4 字节对齐，数据按 4 字节对齐。
// 结尾写入名为 "TRAILER!!!" 的空条目。
type cpioWriter struct {
	// out 底层输出（通常是 gzip writer）。
	out io.Writer
	// ino 自增索引节点号。
	ino uint64
}

// newCpioWriter 创建 cpio 写入器。
func newCpioWriter(out io.Writer) *cpioWriter {
	return &cpioWriter{out: out}
}

// cpioMagic newc 格式的魔数。
const cpioMagic = "070701"

// cpioTrailer 结束条目文件名。
const cpioTrailer = "TRAILER!!!"

// 文件类型位（与 POSIX 一致）。
const (
	cpioModeDir  = 0o040755
	cpioModeFile = 0o100644
	cpioModeExec = 0o100755
)

// hex8 把数值格式化为 8 位十六进制（cpio 头字段格式）。
func hex8(value uint64) string {
	return fmt.Sprintf("%08X", value)
}

// pad 写入填充字节使总长度对齐到 4 字节。
//
// 注意：cpio newc 要求头、文件名、数据各自对齐到 4 字节。
// 之前误写固定 3 字节导致对齐错乱，内核无法解析 initramfs
// （表现为 Kernel panic: VFS: Unable to mount root fs）。
func pad(w io.Writer, written int) error {
	padding := (4 - (written % 4)) % 4
	if padding == 0 {
		return nil
	}
	_, err := w.Write(make([]byte, padding))
	return err
}

// addFile 写入一个文件条目。
func (c *cpioWriter) addFile(name string, content []byte, mode uint32) error {
	c.ino++
	nameBytes := []byte(name + "\x00")

	// 头部：6(magic) + 13×8 字段 = 110 字节。
	header := cpioMagic +
		hex8(c.ino) +
		hex8(uint64(mode)) +
		hex8(0) + // uid
		hex8(0) + // gid
		hex8(1) + // nlink
		hex8(0) + // mtime（固定值保证构建可复现）
		hex8(uint64(len(content))) +
		hex8(0) + // devmajor
		hex8(0) + // devminor
		hex8(0) + // rdevmajor
		hex8(0) + // rdevminor
		hex8(uint64(len(nameBytes))) +
		hex8(0) // check

	written := 0
	if _, err := io.WriteString(c.out, header); err != nil {
		return err
	}
	written += len(header)

	if _, err := c.out.Write(nameBytes); err != nil {
		return err
	}
	written += len(nameBytes)
	if err := pad(c.out, written); err != nil {
		return err
	}

	if _, err := c.out.Write(content); err != nil {
		return err
	}
	return pad(c.out, len(content))
}

// addDir 写入一个目录条目。
func (c *cpioWriter) addDir(name string, mode uint32) error {
	return c.addFile(name+"/", nil, cpioModeDir|(mode&0o777))
}

// finish 写入结束标记。
func (c *cpioWriter) finish() error {
	return c.addFile(cpioTrailer, nil, 0)
}

// 保留 gzip 引用以备压缩级别调优。
var _ = gzip.BestCompression
var _ = os.FileMode(0o644)

// BuildMinimalInitramfsForTest 生成仅含 /init 的最小 initramfs（诊断用）。
//
// 用途：区分「内核/VZ 加载 initramfs 失败」与「initramfs 内容错误」。
// 若最小包能启动到执行 /init，则写入器正确，问题在内容组装。
func BuildMinimalInitramfsForTest(output, busyboxPath string) error {
	busyboxContent, err := os.ReadFile(busyboxPath)
	if err != nil {
		return err
	}

	tempOutput := output + ".part"
	file, err := os.OpenFile(tempOutput, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return err
	}
	gzipWriter := gzip.NewWriter(file)
	writer := newCpioWriter(gzipWriter)

	initScript := "#!/bin/busybox sh\necho INIT-RUNS-OK\nbusybox poweroff -f\n"
	if err := writer.addFile("init", []byte(initScript), cpioModeExec); err != nil {
		return err
	}
	if err := writer.addFile("bin/busybox", busyboxContent, cpioModeExec); err != nil {
		return err
	}
	if err := writer.finish(); err != nil {
		return err
	}
	if err := gzipWriter.Close(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(tempOutput, output)
}

// BuildFullInitramfsForTest 用 cpio 写入器生成诊断用 initramfs。
//
// 与 BuildMinimalInitramfsForTest 配合：生成「同内容」的两个归档
// （手写打包器 vs cpio 写入器），字节对比定位格式差异。
func BuildFullInitramfsForTest(output, busyboxPath, agentPath, initScript string) error {
	busyboxContent, err := os.ReadFile(busyboxPath)
	if err != nil {
		return err
	}
	agentContent, err := os.ReadFile(agentPath)
	if err != nil {
		return err
	}

	tempOutput := output + ".part"
	file, err := os.OpenFile(tempOutput, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return err
	}
	gzipWriter := gzip.NewWriter(file)
	writer := newCpioWriter(gzipWriter)

	entries := []struct {
		name    string
		content []byte
		mode    uint32
	}{
		{name: ".", mode: cpioModeDir | 0o755},
		{name: "bin", mode: cpioModeDir | 0o755},
		{name: "bin/busybox", content: busyboxContent, mode: cpioModeExec},
		{name: "init", content: []byte(initScript), mode: cpioModeExec},
		{name: "app", mode: cpioModeDir | 0o755},
		{name: "app/xrepo", content: agentContent, mode: cpioModeExec},
	}
	for i, e := range entries {
		if err := writer.addFile(e.name, e.content, e.mode); err != nil {
			return err
		}
		_ = i
	}
	if err := writer.finish(); err != nil {
		return err
	}
	if err := gzipWriter.Close(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(tempOutput, output)
}

// newCpioWriterFromBytes 基于 bytes.Buffer 的诊断用写入器。
func newCpioWriterFromBytes(out *bytes.Buffer) *byteCpioWriter {
	return &byteCpioWriter{out: out}
}

// byteCpioWriter 面向 bytes.Buffer 的 cpio 写入器（诊断用）。
type byteCpioWriter struct {
	out *bytes.Buffer
	ino uint64
}

// addFileHex 按十进制模式串写入条目。
func (c *byteCpioWriter) addFileHex(name string, content []byte, mode string, ino int) {
	c.ino = uint64(ino)
	fmt.Fprintf(c.out, "070701")
	fmt.Fprintf(c.out, "%08X", c.ino)
	fmt.Fprintf(c.out, "%08X", hexModeOf(mode))
	fmt.Fprintf(c.out, "%08X", 0)
	fmt.Fprintf(c.out, "%08X", 0)
	fmt.Fprintf(c.out, "%08X", 1)
	fmt.Fprintf(c.out, "%08X", 0)
	fmt.Fprintf(c.out, "%08X", len(content))
	fmt.Fprintf(c.out, "%08X", 0)
	fmt.Fprintf(c.out, "%08X", 0)
	fmt.Fprintf(c.out, "%08X", 0)
	fmt.Fprintf(c.out, "%08X", 0)
	fmt.Fprintf(c.out, "%08X", len(name)+1)
	fmt.Fprintf(c.out, "%08X", 0)
	nameBytes := append([]byte(name), 0)
	c.out.Write(nameBytes)
	padBuffer(c.out, 110+len(nameBytes))
	c.out.Write(content)
	padBuffer(c.out, len(content))
}

// finish 写入结束标记。
func (c *byteCpioWriter) finish() {
	fmt.Fprintf(c.out, "070701")
	for i := 0; i < 13; i++ {
		fmt.Fprintf(c.out, "00000000")
	}
	fmt.Fprintf(c.out, "TRAILER!!!\x00")
	padBuffer(c.out, 110)
}

// hexModeOf 八进制模式串转数值。
func hexModeOf(mode string) uint64 {
	var v uint64
	fmt.Sscanf(mode, "%o", &v)
	return v
}

// padBuffer 对齐 bytes.Buffer。
func padBuffer(w *bytes.Buffer, n int) {
	for n%4 != 0 {
		w.WriteByte(0)
		n++
	}
}

// NewByteCpioWriter 创建基于 bytes.Buffer 的写入器（诊断用）。
func NewByteCpioWriter(out *bytes.Buffer) *ByteCpioWriter {
	return &ByteCpioWriter{out: out}
}

// ByteCpioWriter 面向 bytes.Buffer 的 cpio 写入器（诊断用）。
type ByteCpioWriter struct {
	out *bytes.Buffer
	ino uint64
}

// AddFileHex 按八进制模式串写入条目。
func (c *ByteCpioWriter) AddFileHex(name string, content []byte, mode string, ino int) {
	c.ino = uint64(ino)
	fmt.Fprintf(c.out, "070701")
	fmt.Fprintf(c.out, "%08X", c.ino)
	fmt.Fprintf(c.out, "%08X", octalOf(mode))
	fmt.Fprintf(c.out, "%08X", 0)
	fmt.Fprintf(c.out, "%08X", 0)
	fmt.Fprintf(c.out, "%08X", 1)
	fmt.Fprintf(c.out, "%08X", 0)
	fmt.Fprintf(c.out, "%08X", len(content))
	fmt.Fprintf(c.out, "%08X", 0)
	fmt.Fprintf(c.out, "%08X", 0)
	fmt.Fprintf(c.out, "%08X", 0)
	fmt.Fprintf(c.out, "%08X", 0)
	fmt.Fprintf(c.out, "%08X", len(name)+1)
	fmt.Fprintf(c.out, "%08X", 0)
	nameBytes := append([]byte(name), 0)
	c.out.Write(nameBytes)
	padByte(c.out, 110+len(nameBytes))
	c.out.Write(content)
	padByte(c.out, len(content))
}

// Finish 写入结束标记。
func (c *ByteCpioWriter) Finish() {
	fmt.Fprintf(c.out, "070701")
	for i := 0; i < 13; i++ {
		fmt.Fprintf(c.out, "00000000")
	}
	c.out.WriteString("TRAILER!!!\x00")
	padByte(c.out, 110)
}

// octalOf 八进制模式串转数值。
func octalOf(mode string) uint64 {
	var v uint64
	fmt.Sscanf(mode, "%o", &v)
	return v
}

// padByte 对齐 bytes.Buffer 到 4 字节。
func padByte(w *bytes.Buffer, n int) {
	for n%4 != 0 {
		w.WriteByte(0)
		n++
	}
}
