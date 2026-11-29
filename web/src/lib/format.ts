/** 字节数人性化展示（与 CLI 的口径一致）。 */
export function formatBytes(size: number | string): string {
  const value = typeof size === "string" ? Number(size) : size;
  if (!Number.isFinite(value)) return "—";
  if (value < 1024) return `${value} B`;
  const units = ["KB", "MB", "GB", "TB", "PB"];
  let n = value;
  for (const unit of units) {
    n /= 1024;
    if (n < 1024) return `${n.toFixed(2)} ${unit}`;
  }
  return `${(n / 1024).toFixed(2)} EB`;
}

/** 时间展示：当天显示时分秒，跨天显示完整日期。 */
export function formatTime(value: string | undefined): string {
  if (!value) return "—";
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  const now = new Date();
  const sameDay = date.toDateString() === now.toDateString();
  const pad = (n: number) => String(n).padStart(2, "0");
  const hms = `${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`;
  return sameDay
    ? hms
    : `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${hms}`;
}

/** 摘要截短：sha256:xxxx → 前 19 位。 */
export function shortDigest(digest: string | undefined): string {
  if (!digest) return "—";
  return digest.length > 19 ? digest.slice(0, 19) : digest;
}

/** 缩短镜像引用：去掉 registry 前缀。 */
export function shortImageRef(image: string | undefined): string {
  if (!image) return "—";
  const idx = image.indexOf("/");
  if (idx > 0) {
    const first = image.substring(0, idx);
    if (first.includes(".") || first.includes(":") || first === "localhost") {
      return image.substring(idx + 1);
    }
  }
  return image;
}

export function roleLabel(role: string | undefined): string {
  switch (role) {
    case "admin":
      return "管理员";
    case "developer":
      return "开发者";
    case "reader":
      return "只读用户";
    default:
      return role ?? "—";
  }
}
