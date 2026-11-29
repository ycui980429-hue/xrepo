/**
 * 统一 API 客户端。
 *
 * 令牌保存在 sessionStorage（关闭标签页即失效）；自动附带 Authorization、
 * 解析统一响应体 {code,message,data}，code != 0 时抛业务错误。
 */
const TOKEN_KEY = "xrepo.token";

export const getToken = () => sessionStorage.getItem(TOKEN_KEY) ?? "";
/** 预留：服务端部署版未来提供 Web 登录时使用（当前令牌经 xrepo login 写入）。 */
export const setToken = (token: string) => sessionStorage.setItem(TOKEN_KEY, token);

export class ApiError extends Error {
  constructor(
    message: string,
    public code: number,
  ) {
    super(message);
  }
}

export async function api<T = unknown>(
  path: string,
  options: { method?: string; json?: unknown; body?: BodyInit } = {},
): Promise<T> {
  const headers: Record<string, string> = { Accept: "application/json" };
  const token = getToken();
  if (token) headers.Authorization = `Bearer ${token}`;
  if (options.json !== undefined) {
    headers["Content-Type"] = "application/json";
    options.body = JSON.stringify(options.json);
  }

  let response: Response;
  // 挂起请求不设上限会让加载态永转；90s 覆盖慢接口（镜像导入走独立
  // 的 multipart fetch，不经过这里）。
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), 90_000);
  try {
    response = await fetch("/api/v1" + path, {
      method: options.method ?? "GET",
      headers,
      body: options.body,
      signal: controller.signal,
    });
  } catch {
    throw new ApiError(
      controller.signal.aborted ? "请求超时（90 秒）" : "无法连接服务端",
      -1,
    );
  } finally {
    clearTimeout(timer);
  }

  const body = await response.json().catch(() => ({
    code: -1,
    message: `服务端返回非 JSON 内容（HTTP ${response.status}）`,
  }));
  if (body.code === 10002) {
    throw new ApiError("未获得访问授权，请确认服务端已启用本机免登录模式", 10002);
  }
  if (body.code !== 0) {
    throw new ApiError(body.message || `请求失败（code=${body.code}）`, body.code ?? -1);
  }
  return body.data as T;
}

/** 统一响应的分页结构。 */
export interface Page<T> {
  items: T[];
  total: number;
}
