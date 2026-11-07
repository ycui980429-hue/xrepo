package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
)

// multipartWriter 轻量 multipart 表单构造器，避免为上传单独引入依赖。
type multipartWriter struct {
	// writer 底层 multipart 写入器。
	writer *multipart.Writer
}

// newMultipartWriter 创建表单构造器。
func newMultipartWriter(target io.Writer) *multipartWriter {
	return &multipartWriter{writer: multipart.NewWriter(target)}
}

// contentType 返回表单 Content-Type（含 boundary）。
func (m *multipartWriter) contentType() string {
	return m.writer.FormDataContentType()
}

// writeField 写入普通文本字段。
func (m *multipartWriter) writeField(key, value string) error {
	if err := m.writer.WriteField(key, value); err != nil {
		return fmt.Errorf("写入表单字段 %s 失败: %w", key, err)
	}
	return nil
}

// writeFile 写入文件字段，流式读取避免整文件载入内存。
func (m *multipartWriter) writeFile(field, filePath string) error {
	file, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("打开文件失败: %w", err)
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("读取文件信息失败: %w", err)
	}

	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition",
		fmt.Sprintf(`form-data; name="%s"; filename="%s"`, field, filepath.Base(filePath)))
	header.Set("Content-Type", "application/octet-stream")

	part, err := m.writer.CreatePart(header)
	if err != nil {
		return fmt.Errorf("创建表单文件段失败: %w", err)
	}
	if _, err := io.Copy(part, io.LimitReader(file, info.Size())); err != nil {
		return fmt.Errorf("写入表单文件失败: %w", err)
	}
	return nil
}

// close 结束表单写入。
func (m *multipartWriter) close() error {
	return m.writer.Close()
}

// credentialStore 客户端凭证存储，保存在用户主目录下的配置文件中。
type credentialStore struct {
	// path 配置文件路径。
	path string
}

// credential 单个服务端凭证。
type credential struct {
	// Server 服务端地址。
	Server string `json:"server"`
	// Username 用户名。
	Username string `json:"username"`
	// Password 密码；离线内网场景按明文保存，建议限制文件权限为 0600。
	Password string `json:"password"`
	// Token 最近一次登录令牌。
	Token string `json:"token"`
	// UpdatedAt 更新时间。
	UpdatedAt int64 `json:"updatedAt"`
}

// credentialsFile 凭证文件结构。
type credentialsFile struct {
	// Current 当前默认服务端。
	Current string `json:"current"`
	// Servers 服务端到凭证的映射。
	Servers map[string]*credential `json:"servers"`
}

// defaultCredentialPath 返回默认凭证文件路径。
//
// 环境变量 XREPO_CLIENT_CONFIG 可整路径覆盖：自动化测试用它把
// 凭证隔离到临时目录，避免测试登录覆盖人工使用的凭证文件
// （此前测试凭证写入真实配置，服务一停用户命令全部失联）。
func defaultCredentialPath() string {
	if custom := strings.TrimSpace(os.Getenv("XREPO_CLIENT_CONFIG")); custom != "" {
		return custom
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".xrepo", "config.json")
}

// newCredentialStore 创建凭证存储，路径为空时使用默认路径。
func newCredentialStore(path string) *credentialStore {
	if path == "" {
		path = defaultCredentialPath()
	}
	return &credentialStore{path: path}
}

// load 读取凭证文件，文件不存在时返回空结构。
func (s *credentialStore) load() (*credentialsFile, error) {
	content, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return &credentialsFile{Servers: map[string]*credential{}}, nil
		}
		return nil, fmt.Errorf("读取客户端配置失败: %w", err)
	}

	data := &credentialsFile{}
	if err := json.Unmarshal(content, data); err != nil {
		return nil, fmt.Errorf("解析客户端配置失败: %w", err)
	}
	if data.Servers == nil {
		data.Servers = map[string]*credential{}
	}
	return data, nil
}

// save 写入凭证文件，权限固定为 0600。
func (s *credentialStore) save(data *credentialsFile) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("创建配置目录失败: %w", err)
	}
	content, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化客户端配置失败: %w", err)
	}
	if err := os.WriteFile(s.path, content, 0o600); err != nil {
		return fmt.Errorf("写入客户端配置失败: %w", err)
	}
	return nil
}

// Set 保存指定服务端的凭证并设为默认。
func (s *credentialStore) Set(server, username, password, token string) error {
	data, err := s.load()
	if err != nil {
		return err
	}
	normalized := normalizeServer(server)
	data.Servers[normalized] = &credential{
		Server:    normalized,
		Username:  username,
		Password:  password,
		Token:     token,
		UpdatedAt: nowUnix(),
	}
	data.Current = normalized
	return s.save(data)
}

// Get 读取指定服务端的凭证。
func (s *credentialStore) Get(server string) (*credential, error) {
	data, err := s.load()
	if err != nil {
		return nil, err
	}
	credential, ok := data.Servers[normalizeServer(server)]
	if !ok {
		return nil, fmt.Errorf("未找到 %s 的登录凭证", server)
	}
	return credential, nil
}

// Remove 删除指定服务端的凭证。
func (s *credentialStore) Remove(server string) error {
	data, err := s.load()
	if err != nil {
		return err
	}
	normalized := normalizeServer(server)
	delete(data.Servers, normalized)
	if data.Current == normalized {
		data.Current = ""
	}
	return s.save(data)
}

// Current 返回当前默认服务端地址。
func (s *credentialStore) Current() (string, error) {
	data, err := s.load()
	if err != nil {
		return "", err
	}
	return data.Current, nil
}

// Prompt 从标准输入读取一行输入，用于交互式密码输入。
func prompt(reader *bufio.Reader, label string) (string, error) {
	fmt.Fprint(os.Stdout, label)
	line, err := reader.ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	return strings.TrimSpace(line), nil
}
