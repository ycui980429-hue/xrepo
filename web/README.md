# xrepo 控制台前端

React 单页应用，构建产物（dist/）由 `web.go` 的 go:embed 编进服务端二进制。

## 技术栈

| 层 | 选型 | 说明 |
|---|---|---|
| 构建 | Vite + TypeScript | 秒级冷构建，产物带内容摘要 |
| 样式 | Tailwind CSS v4 | 设计令牌集中在 index.css 的 @theme |
| UI 原语 | Radix UI（shadcn 模式） | 无障碍与交互已封装，源码在 components/ui 入库可控 |
| 图标 | lucide-react | 16px 描边风格 |
| 数据 | TanStack Query | 缓存/重试/失效统一管理 |
| 状态 | Zustand（仅会话） | 其余状态走 Query 缓存 |
| 反馈 | sonner | toast |

## 命令

```bash
npm install       # 安装依赖
npm run dev       # 开发服务（/api 代理到 127.0.0.1:23567，免登录直接调试）
npm run build     # 产出 dist/
```

## 结构

```
src/
  lib/       api client、hash 路由、格式化、工具
  stores/    Zustand（会话用户）
  hooks/     useRuntime（运行时探测，多视图共享）
  components/ui    按钮输入框表格弹窗等原语
  views/     八个路由视图（repositories/containers/volumes/networks/import/ops/audit/settings）
```

## 约定

- 路由用 hash（#/containers），SPA 兜底由服务端处理，刷新不 404
- 所有列表查询走 TanStack Query，刷新 = invalidate
- 空状态只陈述事实（「暂无容器」），动作在工具栏，不写操作教学
- 表头带 scope、当前导航带 aria-current、弹窗关闭钮带 aria-label
