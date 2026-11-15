package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/errs"
)

// execHost 容器内执行的可选驱动接口（native 实现，docker 驱动亦可用其原生 exec）。
type execHost interface {
	ExecContainer(ctx context.Context, idOrName string,
		command []string, user, workdir string, env []string) (string, int, error)
}

// renameHost 容器重命名的可选驱动接口。
type renameHost interface {
	RenameContainer(ctx context.Context, idOrName, newName string) error
}

// ContainerExec 在容器内执行命令（docker exec 语义）。
//
// 返回输出与退出码；-it 的 TTY 交互在后续版本提供（当前为同步捕获）。
func (s *ContainerService) ContainerExec(ctx context.Context, name string,
	command []string, user, workdir string, env []string) (string, int, error) {
	if err := s.requireDriver(); err != nil {
		return "", -1, err
	}
	if len(command) == 0 {
		return "", -1, errs.Newf(codes.ParamInvalid, "缺少要执行的命令")
	}
	record, err := s.containers.GetByName(ctx, name)
	if err != nil {
		return "", -1, errs.Wrap(codes.DatabaseError, err)
	}
	if record == nil {
		return "", -1, errs.Newf(codes.NotFound, "容器 %s 不存在或不受 xrepo 管理", name)
	}
	if record.State != "running" {
		return "", -1, errs.Newf(codes.Conflict, "容器 %s 未在运行（当前 %s）", name, record.State)
	}

	execDriver, ok := s.driver.(execHost)
	if !ok {
		return "", -1, errs.Newf(codes.Forbidden, "当前运行时驱动不支持容器内执行")
	}
	output, exitCode, err := execDriver.ExecContainer(ctx, record.RuntimeId, command, user, workdir, env)
	if err != nil {
		return "", -1, errs.Wrapf(codes.StorageError, err, "exec 失败")
	}
	s.audit.Record(ctx, AuditEntry{
		Username: name, Action: "container.exec", Resource: name,
		Result: "success", Detail: strings.Join(command, " "),
	})
	return output, exitCode, nil
}

// RenameContainer 重命名容器（docker rename 语义）。
func (s *ContainerService) RenameContainer(ctx context.Context, oldName, newName, operator string) error {
	if err := s.requireDriver(); err != nil {
		return err
	}
	record, err := s.containers.GetByName(ctx, oldName)
	if err != nil {
		return errs.Wrap(codes.DatabaseError, err)
	}
	if record == nil {
		return errs.Newf(codes.NotFound, "容器 %s 不存在", oldName)
	}
	if strings.TrimSpace(newName) == "" {
		return errs.Newf(codes.ParamInvalid, "新名称不能为空")
	}

	renameDriver, ok := s.driver.(renameHost)
	if !ok {
		return errs.Newf(codes.Forbidden, "当前运行时驱动不支持重命名")
	}
	if err := renameDriver.RenameContainer(ctx, record.RuntimeId, newName); err != nil {
		return errs.Newf(codes.Conflict, "重命名失败：%v", err)
	}

	if err := s.containers.UpdateName(ctx, record.Id, newName); err != nil {
		return errs.Wrap(codes.DatabaseError, err)
	}
	s.audit.Record(ctx, AuditEntry{
		Username: operator, Action: "container.rename",
		Resource: oldName + " → " + newName, Result: "success",
	})
	return nil
}

// Ensure log/fmt usage for future fields.
var _ = fmt.Sprintf
