package cli

import (
	"flag"
	"testing"
)

// TestNormalizeServer 验证服务端地址规范化。
func TestNormalizeServer(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{input: "", want: "http://127.0.0.1:9090"},
		{input: "10.0.0.10:9090", want: "http://10.0.0.10:9090"},
		{input: "http://10.0.0.10:9090/", want: "http://10.0.0.10:9090"},
		{input: "https://registry.example.com", want: "https://registry.example.com"},
		{input: "  http://127.0.0.1:9090  ", want: "http://127.0.0.1:9090"},
	}

	for _, tc := range cases {
		t.Run(tc.input, func(t *testing.T) {
			if got := normalizeServer(tc.input); got != tc.want {
				t.Fatalf("期望 %s，实际 %s", tc.want, got)
			}
		})
	}
}

// TestParseImageRef 验证镜像引用拆分。
func TestParseImageRef(t *testing.T) {
	cases := []struct {
		ref        string
		repository string
		reference  string
		wantErr    bool
	}{
		{ref: "nginx:1.25", repository: "nginx", reference: "1.25"},
		{ref: "library/nginx", repository: "library/nginx", reference: "latest"},
		{ref: "library/nginx:1.25", repository: "library/nginx", reference: "1.25"},
		{ref: "localhost:5000/team/api:v2", repository: "localhost:5000/team/api", reference: "v2"},
		{ref: "nginx@sha256:abc", repository: "nginx", reference: "sha256:abc"},
		{ref: "", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.ref, func(t *testing.T) {
			repository, reference, err := parseImageRef(tc.ref)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("期望解析失败: %q", tc.ref)
				}
				return
			}
			if err != nil {
				t.Fatalf("解析失败: %v", err)
			}
			if repository != tc.repository || reference != tc.reference {
				t.Fatalf("期望 (%s, %s)，实际 (%s, %s)",
					tc.repository, tc.reference, repository, reference)
			}
		})
	}
}

// TestSplitHostPort 验证监听地址拆分。
func TestSplitHostPort(t *testing.T) {
	cases := []struct {
		addr     string
		wantHost string
		wantPort int
		wantErr  bool
	}{
		{addr: "0.0.0.0:9090", wantHost: "0.0.0.0", wantPort: 9090},
		{addr: "127.0.0.1:19090", wantHost: "127.0.0.1", wantPort: 19090},
		{addr: ":8080", wantHost: "0.0.0.0", wantPort: 8080},
		{addr: "9090", wantHost: "0.0.0.0", wantPort: 9090},
		{addr: "", wantErr: true},
		{addr: "host:abc", wantErr: true},
		{addr: "host:0", wantErr: true},
		{addr: "host:70000", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.addr, func(t *testing.T) {
			host, port, err := splitHostPort(tc.addr)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("期望解析失败: %q", tc.addr)
				}
				return
			}
			if err != nil {
				t.Fatalf("解析失败: %v", err)
			}
			if host != tc.wantHost || port != tc.wantPort {
				t.Fatalf("期望 (%s, %d)，实际 (%s, %d)", tc.wantHost, tc.wantPort, host, port)
			}
		})
	}
}

// TestHumanBytes 验证体积格式化。
func TestHumanBytes(t *testing.T) {
	cases := []struct {
		size int64
		want string
	}{
		{size: 0, want: "0 B"},
		{size: 512, want: "512 B"},
		{size: 1024, want: "1.00 KB"},
		{size: 1536, want: "1.50 KB"},
		{size: 1024 * 1024, want: "1.00 MB"},
		{size: 3 * 1024 * 1024 * 1024, want: "3.00 GB"},
	}

	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) {
			if got := humanBytes(tc.size); got != tc.want {
				t.Fatalf("期望 %s，实际 %s", tc.want, got)
			}
		})
	}
}

// TestReorderArgs 验证选项前置重排，使「位置参数在前 + 选项在后」的写法可用。
func TestReorderArgs(t *testing.T) {
	// 与实际命令保持一致：长短名同时注册，短名由 StringVar 追加。
	flags := flag.NewFlagSet("test", flag.ContinueOnError)
	filePath := flags.String("file", "", "")
	flags.StringVar(filePath, "f", "", "")
	format := flags.String("format", "", "")
	overwrite := flags.Bool("overwrite", false, "")
	_ = format
	_ = overwrite

	cases := []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "位置参数在前",
			args: []string{"library/nginx:v1", "-f", "out.tar"},
			want: []string{"-f", "out.tar", "library/nginx:v1"},
		},
		{
			name: "选项在前保持不变",
			args: []string{"--format", "oci", "library/nginx:v1"},
			want: []string{"--format", "oci", "library/nginx:v1"},
		},
		{
			name: "布尔选项不吞值",
			args: []string{"library/nginx:v1", "--overwrite"},
			want: []string{"--overwrite", "library/nginx:v1"},
		},
		{
			name: "等号形式保留",
			args: []string{"library/nginx:v1", "--format=oci"},
			want: []string{"--format=oci", "library/nginx:v1"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := reorderArgs(flags, tc.args)
			if len(got) != len(tc.want) {
				t.Fatalf("长度不一致：期望 %v，实际 %v", tc.want, got)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("期望 %v，实际 %v", tc.want, got)
				}
			}
		})
	}
}

// TestHumanBytesEdge 验证极端值不 panic。
func TestHumanBytesEdge(t *testing.T) {
	if got := humanBytes(-1); got == "" {
		t.Fatal("负数体积不应返回空字符串")
	}
	// 超过 EB 时回退到 EB 单位。
	large := int64(1) << 62
	if got := humanBytes(large); got == "" {
		t.Fatal("超大体积不应返回空字符串")
	}
}

// TestParsePortBindings 验证端口参数解析。
func TestParsePortBindings(t *testing.T) {
	cases := []struct {
		name      string
		input     []string
		wantLen   int
		wantHost  int
		wantCont  int
		wantProto string
		wantErr   bool
	}{
		{
			name: "宿主机到容器", input: []string{"8080:80"}, wantLen: 1,
			wantHost: 8080, wantCont: 80, wantProto: "tcp",
		},
		{
			name: "仅容器端口", input: []string{"80"}, wantLen: 1,
			wantHost: 0, wantCont: 80, wantProto: "tcp",
		},
		{
			name: "udp 协议", input: []string{"53:53/udp"}, wantLen: 1,
			wantHost: 53, wantCont: 53, wantProto: "udp",
		},
		{
			name: "多个映射", input: []string{"8080:80", "8443:443"}, wantLen: 2,
		},
		{name: "端口越界", input: []string{"99999:80"}, wantErr: true},
		{name: "非数字", input: []string{"abc:80"}, wantErr: true},
		{name: "空值", input: []string{""}, wantLen: 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := parsePortBindings(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("期望解析失败: %v", tc.input)
				}
				return
			}
			if err != nil {
				t.Fatalf("解析失败: %v", err)
			}
			if len(result) != tc.wantLen {
				t.Fatalf("期望 %d 项，实际 %d", tc.wantLen, len(result))
			}
			if tc.wantLen == 1 && tc.wantCont > 0 {
				if result[0]["containerPort"] != tc.wantCont {
					t.Fatalf("容器端口错误: %v", result[0]["containerPort"])
				}
				if host, _ := result[0]["hostPort"].(int); host != tc.wantHost {
					t.Fatalf("宿主机端口错误: %v", result[0]["hostPort"])
				}
				if result[0]["protocol"] != tc.wantProto {
					t.Fatalf("协议错误: %v", result[0]["protocol"])
				}
			}
		})
	}
}

// TestParseVolumeMount 验证挂载参数解析。
func TestParseVolumeMount(t *testing.T) {
	cases := []struct {
		name    string
		input   string
		wantRO  bool
		wantErr bool
	}{
		{name: "普通挂载", input: "/data:/app/data"},
		{name: "只读挂载", input: "/config:/etc/app:ro", wantRO: true},
		{name: "缺少容器路径", input: "/data", wantErr: true},
		{name: "容器路径非绝对", input: "/data:app/data", wantErr: true},
		{name: "空源", input: ":/app", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mount, err := parseVolumeMount(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("期望解析失败: %q", tc.input)
				}
				return
			}
			if err != nil {
				t.Fatalf("解析失败: %v", err)
			}
			if mount["readOnly"] != tc.wantRO {
				t.Fatalf("只读标记错误: %v", mount["readOnly"])
			}
		})
	}
}

// TestFormatLimitsAndPorts 验证限制与端口展示。
func TestFormatCpuAndMb(t *testing.T) {
	if got := formatCpu(0); got != "不限" {
		t.Fatalf("0 应显示不限，实际 %s", got)
	}
	if got := formatCpu(1.5); got != "1.5 核" {
		t.Fatalf("CPU 格式错误: %s", got)
	}
	if got := formatMb(0); got != "不限" {
		t.Fatalf("0 MB 应显示不限，实际 %s", got)
	}
	if got := formatMb(512); got != "512 MB" {
		t.Fatalf("MB 格式错误: %s", got)
	}
	if got := formatMb(2048); got != "2.0 GB" {
		t.Fatalf("GB 格式错误: %s", got)
	}
}

// TestFormatPortsCompact 验证端口展示格式。
func TestFormatPortsCompact(t *testing.T) {
	ports := []portBindingItem{
		{ContainerPort: 80, HostPort: 8080, Protocol: "tcp"},
		{ContainerPort: 443, HostPort: 0, Protocol: "tcp"},
	}
	if got := formatPorts(ports); got != "80→8080/tcp,443/tcp" {
		t.Fatalf("端口格式错误: %s", got)
	}
	if got := formatPorts(nil); got != "—" {
		t.Fatalf("空端口应显示占位符，实际 %s", got)
	}
}

// TestStringListFlag 验证可重复参数累积。
func TestStringListFlag(t *testing.T) {
	list := &stringListFlag{}
	if err := list.Set("8080:80"); err != nil {
		t.Fatalf("设置失败: %v", err)
	}
	if err := list.Set("8443:443"); err != nil {
		t.Fatalf("设置失败: %v", err)
	}
	if len(*list) != 2 {
		t.Fatalf("应累积 2 项，实际 %d", len(*list))
	}

	// 逗号分隔应拆分为多值。
	comma := &stringListFlag{}
	if err := comma.Set("A=1,B=2"); err != nil {
		t.Fatalf("设置失败: %v", err)
	}
	if len(*comma) != 2 {
		t.Fatalf("逗号分隔应拆为 2 项，实际 %d", len(*comma))
	}

	if got := list.String(); got != "8080:80,8443:443" {
		t.Fatalf("String() 输出错误: %s", got)
	}
}

// TestSplitLines 验证按行拆分。
func TestSplitLines(t *testing.T) {
	if got := splitLines(""); got != nil {
		t.Fatalf("空内容应返回 nil，实际 %v", got)
	}
	if got := splitLines("a\nb\n"); len(got) != 2 {
		t.Fatalf("应忽略末尾空行，实际 %d 行", len(got))
	}
	if got := splitLines("a\r\nb"); len(got) != 2 {
		t.Fatalf("应处理 CRLF，实际 %d 行", len(got))
	}
}

// TestStateLabelOf 验证容器状态标签。
func TestStateLabelOf(t *testing.T) {
	cases := map[string]string{
		"running": "运行中",
		"exited":  "已退出",
		"created": "已创建",
		"paused":  "已暂停",
		"missing": "已丢失",
	}
	for state, want := range cases {
		if got := stateLabelOf(state); got != want {
			t.Fatalf("%s 期望 %s，实际 %s", state, want, got)
		}
	}
}

// TestShortImage 验证镜像引用缩短。
func TestShortImage(t *testing.T) {
	if got := shortImage("127.0.0.1:9090/library/nginx:1.25"); got != "library/nginx:1.25" {
		t.Fatalf("应剥离 registry 前缀，实际 %s", got)
	}
	if got := shortImage("library/redis:7"); got != "library/redis:7" {
		t.Fatalf("无前缀时应原样返回，实际 %s", got)
	}
}
