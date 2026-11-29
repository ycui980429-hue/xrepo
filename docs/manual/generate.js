// xrepo 操作手册 Word 文档生成脚本。
//
// 用途：每当 CLI 新增或变更命令，修改本脚本对应章节后重新运行：
//   cd docs/manual && bun run generate.js
// 生成产物：docs/xrepo-操作手册.docx
// 同时必须在本脚本末尾的「版本记录」表格中登记一条变更记录。
//
// 运行环境：Node.js 或 Bun，依赖 docx 包（package.json 已声明）。

const {
  Document, Packer, Paragraph, TextRun, Table, TableRow, TableCell,
  PageBreak, Header, Footer, PageNumber, NumberFormat, SectionType,
  AlignmentType, HeadingLevel, WidthType, BorderStyle, ShadingType,
  TableLayoutType, LevelFormat, TableOfContents,
} = require("docx");
const fs = require("fs");

// ─────────────────────────────────────────────
// 调色板（DM-1 深青 · 科技风；正文表格用降饱和表头色）
// ─────────────────────────────────────────────
const P = {
  bg: "162235",
  titleColor: "FFFFFF",
  subtitleColor: "B0B8C0",
  metaColor: "90989F",
  footerColor: "687078",
  accent: "37DCF2",
  heading: "0A1628",
  body: "000000",
  secondary: "506070",
  tableHeaderBg: "1B6B7A",
  tableHeaderText: "FFFFFF",
  innerLine: "C8DDE2",
  surface: "EDF3F5",
  codeBg: "F4F7F8",
};

const NB = { style: BorderStyle.NONE, size: 0, color: "FFFFFF" };
const noBorders = { top: NB, bottom: NB, left: NB, right: NB };
const allNoBorders = { top: NB, bottom: NB, left: NB, right: NB, insideHorizontal: NB, insideVertical: NB };

// ─────────────────────────────────────────────
// 通用构件
// ─────────────────────────────────────────────

// 章标题（进入目录）。
function h1(text) {
  return new Paragraph({
    heading: HeadingLevel.HEADING_1,
    spacing: { before: 400, after: 200, line: 380, lineRule: "atLeast" },
    children: [new TextRun({ text, bold: true, size: 32, color: P.heading, font: { ascii: "Calibri", eastAsia: "Hiragino Sans GB" } })],
  });
}

// 节标题。
function h2(text) {
  return new Paragraph({
    heading: HeadingLevel.HEADING_2,
    spacing: { before: 280, after: 140, line: 340, lineRule: "atLeast" },
    children: [new TextRun({ text, bold: true, size: 28, color: P.heading, font: { ascii: "Calibri", eastAsia: "Hiragino Sans GB" } })],
  });
}

// 正文段落（两字符首行缩进、两端对齐、1.3 倍行距）。
function body(text, opts) {
  const runs = [];
  if (Array.isArray(text)) {
    for (const seg of text) {
      runs.push(new TextRun({
        text: seg.text, bold: !!seg.bold, size: 24,
        color: seg.color || P.body,
        font: { ascii: "Calibri", eastAsia: "Hiragino Sans GB" },
      }));
    }
  } else {
    runs.push(new TextRun({ text, size: 24, color: P.body, font: { ascii: "Calibri", eastAsia: "Hiragino Sans GB" } }));
  }
  return new Paragraph({
    alignment: AlignmentType.JUSTIFIED,
    indent: { firstLine: 420 },
    spacing: { line: 312, after: (opts && opts.after) || 80 },
    children: runs,
  });
}

// 代码块（等宽字体、浅底色、左侧强调线）。
function code(lines) {
  const paras = [];
  lines.forEach((line, i) => {
    paras.push(new Paragraph({
      spacing: { line: 312, before: i === 0 ? 60 : 0, after: i === lines.length - 1 ? 120 : 0 },
      indent: { left: 300 },
      shading: { type: ShadingType.CLEAR, fill: P.codeBg },
      border: { left: { style: BorderStyle.SINGLE, size: 12, color: P.tableHeaderBg, space: 8 } },
      children: [new TextRun({ text: line === "" ? " " : line, size: 20, color: "1A2B36", font: { ascii: "Courier New", eastAsia: "Hiragino Sans GB" } })],
    }));
  });
  return paras;
}

// 表格标题。
function tableCaption(text) {
  return new Paragraph({
    keepNext: true,
    spacing: { before: 160, after: 80 },
    children: [new TextRun({ text, bold: true, size: 21, color: P.heading, font: { ascii: "Calibri", eastAsia: "Hiragino Sans GB" } })],
  });
}

// 单元格。
function cell(text, opts) {
  const o = opts || {};
  return new TableCell({
    width: { size: o.width || 30, type: WidthType.PERCENTAGE },
    shading: o.fill ? { type: ShadingType.CLEAR, fill: o.fill } : undefined,
    margins: { top: 70, bottom: 70, left: 130, right: 130 },
    verticalAlign: "center",
    children: [new Paragraph({
      spacing: { line: 312 },
      children: [new TextRun({
        text: String(text), bold: !!o.bold, size: o.size || 21,
        color: o.color || P.body,
        font: o.mono
          ? { ascii: "Courier New", eastAsia: "Hiragino Sans GB" }
          : { ascii: "Calibri", eastAsia: "Hiragino Sans GB" },
      })],
    })],
  });
}

// 业务表格（横线风格：上下强调线 + 内部细横线，表头深青底白字）。
function bizTable(headers, widths, rows) {
  return new Table({
    width: { size: 100, type: WidthType.PERCENTAGE },
    layout: TableLayoutType.FIXED,
    borders: {
      top: { style: BorderStyle.SINGLE, size: 6, color: P.tableHeaderBg },
      bottom: { style: BorderStyle.SINGLE, size: 6, color: P.tableHeaderBg },
      left: NB, right: NB,
      insideHorizontal: { style: BorderStyle.SINGLE, size: 2, color: P.innerLine },
      insideVertical: NB,
    },
    rows: [
      new TableRow({
        tableHeader: true,
        cantSplit: true,
        children: headers.map((t, i) => cell(t, { width: widths[i], bold: true, fill: P.tableHeaderBg, color: P.tableHeaderText })),
      }),
      ...rows.map((r, ri) => new TableRow({
        cantSplit: true,
        children: r.map((t, ci) => cell(t, {
          width: widths[ci],
          fill: ri % 2 === 1 ? P.surface : undefined,
          mono: ci === 0 || (r[ci] || "").startsWith("xrepo "),
          bold: ci === 0 && String(r[0]).indexOf(" ") < 0,
        })),
      })),
    ],
  });
}

// 提示框（左侧强调线 + 浅底）。
function callout(label, text) {
  return new Paragraph({
    spacing: { line: 312, before: 120, after: 160 },
    indent: { left: 300 },
    shading: { type: ShadingType.CLEAR, fill: P.surface },
    border: { left: { style: BorderStyle.SINGLE, size: 16, color: P.tableHeaderBg, space: 10 } },
    children: [
      new TextRun({ text: label + "  ", bold: true, size: 22, color: P.tableHeaderBg, font: { ascii: "Calibri", eastAsia: "Hiragino Sans GB" } }),
      new TextRun({ text, size: 22, color: P.body, font: { ascii: "Calibri", eastAsia: "Hiragino Sans GB" } }),
    ],
  });
}

// 编号列表项。
function numbered(reference, text) {
  return new Paragraph({
    numbering: { reference, level: 0 },
    spacing: { line: 312, after: 60 },
    children: [new TextRun({ text, size: 24, color: P.body, font: { ascii: "Calibri", eastAsia: "Hiragino Sans GB" } })],
  });
}

// ─────────────────────────────────────────────
// 封面（Recipe R1：整页深底、左对齐、段落边框装饰）
// ─────────────────────────────────────────────

function splitTitleLines(title, charsPerLine) {
  if (title.length <= charsPerLine) return [title];
  const breakAfter = new Set([..."，。、；：！？", ..."的与和及之在于为", ..."-_—–·/", ..." \t"]);
  const lines = [];
  let remaining = title;
  while (remaining.length > charsPerLine) {
    let breakAt = -1;
    for (let i = charsPerLine; i >= Math.floor(charsPerLine * 0.6); i--) {
      if (i < remaining.length && breakAfter.has(remaining[i - 1])) { breakAt = i; break; }
    }
    if (breakAt === -1) {
      const limit = Math.min(remaining.length, Math.ceil(charsPerLine * 1.3));
      for (let i = charsPerLine + 1; i < limit; i++) {
        if (breakAfter.has(remaining[i - 1])) { breakAt = i; break; }
      }
    }
    if (breakAt === -1) breakAt = charsPerLine;
    lines.push(remaining.slice(0, breakAt).trim());
    remaining = remaining.slice(breakAt).trim();
  }
  if (remaining) lines.push(remaining);
  if (lines.length > 1 && lines[lines.length - 1].length <= 2) {
    const last = lines.pop();
    lines[lines.length - 1] += last;
  }
  return lines;
}

function calcTitleLayout(title, maxWidthTwips, preferredPt, minPt) {
  preferredPt = preferredPt || 40; minPt = minPt || 24;
  const charsPerLine = (pt) => Math.floor(maxWidthTwips / (pt * 20));
  let titlePt = preferredPt, lines;
  while (titlePt >= minPt) {
    const cpl = charsPerLine(titlePt);
    if (cpl < 2) { titlePt -= 2; continue; }
    lines = splitTitleLines(title, cpl);
    if (lines.length <= 3) break;
    titlePt -= 2;
  }
  if (!lines || lines.length > 3) { lines = splitTitleLines(title, charsPerLine(minPt)); titlePt = minPt; }
  return { titlePt, titleLines: lines };
}

function calcCoverSpacing(params) {
  const p = Object.assign({ titleLineCount: 1, titlePt: 36, hasSubtitle: false, hasEnglishLabel: false, metaLineCount: 0, fixedHeight: 800, pageHeight: 16838 }, params);
  const SAFETY = 1200;
  const usable = p.pageHeight - SAFETY;
  const titleH = p.titleLineCount * (p.titlePt * 23 + 200);
  const subH = p.hasSubtitle ? (12 * 23 + 600) : 0;
  const engH = p.hasEnglishLabel ? (9 * 23 + 600) : 0;
  const metaH = p.metaLineCount * (10 * 23 + 100);
  const content = titleH + subH + engH + metaH + p.fixedHeight + 3 * 300;
  const remaining = Math.max(usable - content, 400);
  const FOOTER_MIN = 800;
  const rawTop = Math.floor(remaining * 0.45);
  const rawBottom = Math.floor(remaining * 0.45);
  const bottomSpacing = Math.max(rawBottom, FOOTER_MIN);
  const topSpacing = Math.max(rawTop - Math.max(0, FOOTER_MIN - rawBottom), 400);
  return { topSpacing, bottomSpacing };
}

function buildCoverR1(config) {
  const padL = 1200, padR = 800;
  const availableWidth = 11906 - padL - padR - 300;
  const { titlePt, titleLines } = calcTitleLayout(config.title, availableWidth, 40, 24);
  const titleSize = titlePt * 2;
  const spacing = calcCoverSpacing({
    titleLineCount: titleLines.length, titlePt,
    hasSubtitle: !!config.subtitle, hasEnglishLabel: !!config.englishLabel,
    metaLineCount: (config.metaLines || []).length,
    fixedHeight: 400,
  });
  const accentLeft = { style: BorderStyle.SINGLE, size: 8, color: P.accent, space: 12 };
  const children = [];

  children.push(new Paragraph({ spacing: { before: spacing.topSpacing } }));

  if (config.englishLabel) {
    children.push(new Paragraph({
      indent: { left: padL, right: padR }, spacing: { after: 500 },
      border: { bottom: { style: BorderStyle.SINGLE, size: 6, color: P.accent, space: 8 } },
      children: [new TextRun({ text: config.englishLabel.split("").join("  "), size: 18, color: P.accent, font: { ascii: "Calibri", eastAsia: "Hiragino Sans GB" }, characterSpacing: 40 })],
    }));
  }

  for (let i = 0; i < titleLines.length; i++) {
    children.push(new Paragraph({
      indent: { left: padL },
      spacing: { after: i < titleLines.length - 1 ? 100 : 300, line: Math.ceil(titlePt * 23), lineRule: "atLeast" },
      children: [new TextRun({ text: titleLines[i], size: titleSize, bold: true, color: P.titleColor, font: { eastAsia: "Hiragino Sans GB", ascii: "Arial" } })],
    }));
  }

  if (config.subtitle) {
    children.push(new Paragraph({
      indent: { left: padL }, spacing: { after: 800 },
      children: [new TextRun({ text: config.subtitle, size: 24, color: P.subtitleColor, font: { eastAsia: "Hiragino Sans GB", ascii: "Arial" } })],
    }));
  }

  for (const line of (config.metaLines || [])) {
    children.push(new Paragraph({
      indent: { left: padL + 200 }, spacing: { after: 80 },
      border: { left: accentLeft },
      children: [new TextRun({ text: line, size: 24, color: P.metaColor, font: { eastAsia: "Hiragino Sans GB", ascii: "Arial" } })],
    }));
  }

  children.push(new Paragraph({ spacing: { before: spacing.bottomSpacing } }));

  children.push(new Paragraph({
    indent: { left: padL, right: padR },
    border: { top: { style: BorderStyle.SINGLE, size: 2, color: P.accent, space: 8 } },
    spacing: { before: 200 },
    children: [
      new TextRun({ text: config.footerLeft || "", size: 16, color: P.footerColor, font: { ascii: "Arial", eastAsia: "Hiragino Sans GB" } }),
      new TextRun({ text: "                                        ", size: 16, color: P.footerColor }),
      new TextRun({ text: config.footerRight || "", size: 16, color: P.footerColor, font: { ascii: "Arial", eastAsia: "Hiragino Sans GB" } }),
    ],
  }));

  return [new Table({
    width: { size: 100, type: WidthType.PERCENTAGE },
    layout: TableLayoutType.FIXED,
    borders: allNoBorders,
    rows: [new TableRow({
      height: { value: 16838, rule: "exact" },
      children: [new TableCell({
        shading: { type: ShadingType.CLEAR, fill: P.bg }, borders: noBorders,
        verticalAlign: "top",
        children,
      })],
    })],
  })];
}

// ─────────────────────────────────────────────
// 正文内容
// ─────────────────────────────────────────────

const bodyChildren = [];

// ── 第 1 章 产品简介 ──
bodyChildren.push(h1("1. 产品简介"));
bodyChildren.push(body("xrepo 是一个面向信创环境的开源容器平台，单个二进制文件即可同时提供容器镜像仓库与容器运行能力，安装即用、支持完全离线部署，不依赖 Docker 或其他外部容器软件。平台内置自研容器引擎，使用 Linux 内核原生的 namespaces、cgroups 与 overlayfs 机制运行容器；在 macOS 上则通过系统自带的 Virtualization.framework 启动内嵌 Linux 虚拟机，并在虚拟机内运行同一套自研引擎，两条路径均无需安装第三方软件。"));
bodyChildren.push(tableCaption("表 1-1 核心能力一览"));
bodyChildren.push(bizTable(["能力", "说明"], [24, 76], [
  ["镜像仓库", "支持导入 docker save 归档与 OCI Layout，提供标准 OCI Distribution V2 协议，docker、podman、skopeo 可直接拉取"],
  ["容器运行", "自研引擎（native 驱动）在 Linux 上直接运行容器，支持端口、CPU、内存、进程数与磁盘限制"],
  ["macOS 容器", "内嵌 Linux 虚拟机（vm 驱动），经虚拟机监控器直连通道（virtio-vsock）与宿主机通信，任何 macOS 版本可用"],
  ["命令行工具", "xrepo CLI 对标 Docker CLI 的常用命令习惯，覆盖镜像、容器、系统运维全部操作"],
  ["桌面软件", "macOS 桌面版开箱即用，无登录页，本地模式自动以管理员身份工作"],
  ["运维与审计", "环境自检、垃圾回收、导入任务管理、操作审计、用户与令牌管理一应俱全"],
]));
bodyChildren.push(body("本手册面向部署与运维人员，覆盖安装、配置、日常操作、维护与故障排查。命令行是平台的主要操作入口，手册中所有命令均已在 xrepo 1.0.0 上验证。"));

// ── 第 2 章 安装与启动 ──
bodyChildren.push(h1("2. 安装与启动"));
bodyChildren.push(h2("2.1 安装包清单"));
bodyChildren.push(tableCaption("表 2-1 发行包与适用平台"));
bodyChildren.push(bizTable(["发行包", "适用平台", "内容"], [34, 22, 44], [
  ["xrepo-desktop-x.x.x-universal.dmg", "macOS", "桌面软件 + CLI + install-cli.sh 安装脚本"],
  ["xrepo-offline-amd64.tar.gz", "Linux x86_64", "服务端二进制 + systemd 单元 + CLI"],
  ["xrepo-offline-arm64.tar.gz", "Linux ARM64（鲲鹏、飞腾等）", "同上"],
  ["xrepo-darwin-arm64 / xrepo-linux-arm64", "各平台裸二进制", "可执行文件，绿色部署"],
]));
bodyChildren.push(h2("2.2 macOS 安装"));
bodyChildren.push(...code([
  "# 第 1 步：安装 CLI",
  "mkdir -p ~/.local/bin",
  "cp xrepo-cli ~/.local/bin/xrepo",
  "chmod +x ~/.local/bin/xrepo",
  "echo 'export PATH=\"$HOME/.local/bin:$PATH\"' >> ~/.zshrc",
  "source ~/.zshrc",
  "",
  "# 第 2 步：安装桌面软件（可选）",
  "#   双击 DMG，把 xrepo-desktop 拖入 Applications 目录",
  "#   首次打开如被拦截：右键 - 打开 - 再点打开（仅一次）",
  "",
  "# 第 3 步：验证",
  "xrepo version",
]));
bodyChildren.push(h2("2.3 Linux 服务器安装"));
bodyChildren.push(...code([
  "# 离线安装包（推荐）",
  "tar -xzf xrepo-offline-<arch>.tar.gz && cd xrepo-offline-<arch>",
  "sudo ./offline-install.sh",
  "",
  "# 安装后修改配置（管理员密码与仓库地址）",
  "sudo vi /etc/xrepo/config.yaml",
  "",
  "# 启动并设置开机自启",
  "sudo systemctl start xrepo",
  "sudo systemctl enable xrepo",
]));
bodyChildren.push(h2("2.4 启动服务"));
bodyChildren.push(tableCaption("表 2-2 三种启动方式"));
bodyChildren.push(bizTable(["方式", "适用场景", "命令"], [22, 36, 42], [
  ["前台启动", "测试与验证", "xrepo serve --config config.yaml"],
  ["systemd 服务", "Linux 生产环境", "sudo systemctl start xrepo"],
  ["桌面软件", "macOS 日常使用", "打开 xrepo-desktop 应用即可，自动启动内置服务"],
]));
bodyChildren.push(callout("默认账号", "管理员账号为 admin，初始密码 Xrepo@123456。首次使用后请立即执行 xrepo passwd 修改密码。服务启动后管理界面为 http://127.0.0.1:9090（桌面版自动打开窗口），Registry API 为 http://127.0.0.1:9090/v2/。"));
bodyChildren.push(h2("2.5 环境自检"));
bodyChildren.push(body("安装完成后建议先执行自检，确认服务连通性、磁盘空间与容器运行时能力是否就绪。自检会逐项给出通过、告警或失败结论以及修复建议。"));
bodyChildren.push(...code([
  "xrepo doctor    # 深度自检：服务、存储、运行时、cgroup",
  "xrepo status    # 快速概览：健康状态、版本、容量",
]));

// ── 第 3 章 客户端配置与认证 ──
bodyChildren.push(h1("3. 客户端配置与认证"));
bodyChildren.push(body("CLI 客户端通过服务端地址与访问令牌工作。登录一次后凭证持久保存在本机配置文件中，后续命令无需重复认证。桌面版在本机模式下免登录。"));
bodyChildren.push(tableCaption("表 3-1 客户端配置命令"));
bodyChildren.push(bizTable(["命令", "说明", "示例"], [20, 38, 42], [
  ["login", "登录并保存凭证", "xrepo login --server http://127.0.0.1:9090 --username admin --password 'Xrepo@123456'"],
  ["logout", "清除本机凭证", "xrepo logout"],
  ["whoami", "查看当前身份与角色", "xrepo whoami"],
  ["config", "查看客户端当前配置", "xrepo config"],
  ["passwd", "修改当前账号密码", "xrepo passwd --old 旧密码 --new 新密码"],
  ["token", "签发访问令牌，供脚本与 CI 免密使用", "xrepo token create"],
]));
bodyChildren.push(...code([
  "# 远程服务器场景：在 Mac 上管理 Linux 机房里的 xrepo",
  "xrepo login --server http://192.168.31.10:9090 --username admin",
  "xrepo whoami     # 输出当前用户、角色与服务端地址",
]));

// ── 第 4 章 镜像操作 ──
bodyChildren.push(h1("4. 镜像操作"));
bodyChildren.push(h2("4.1 从外部仓库拉取（pull）"));
bodyChildren.push(body("pull 命令对标 docker pull 的使用直觉：不带 -f 参数时，直接从 Docker Hub 或任意 OCI 兼容仓库（ghcr.io、quay.io、自建 Harbor 等）拉取镜像并入库到 xrepo 仓库；带 -f 参数时，从 xrepo 仓库导出镜像到本地归档文件。服务端直连上游仓库完成下载，已存在的数据块自动跳过（内容寻址去重），多架构镜像自动选择匹配服务端架构的版本。"));
bodyChildren.push(tableCaption("表 4-1 pull 命令参数"));
bodyChildren.push(bizTable(["参数", "说明"], [30, 70], [
  ["--platform", "目标平台，如 linux/arm64；默认跟随服务端架构"],
  ["--mirror", "钉死 Docker Hub 镜像源（内网私有代理）；不指定时自动多源容错：环境变量镜像源 → 官方直连 → 内置公共镜像源，首个可用者胜出"],
  ["--remote-username / --remote-password", "上游仓库凭证（拉取私有镜像用）；公开镜像无需提供"],
  ["-f", "输出文件路径；提供时语义变为从 xrepo 导出归档"],
]));
bodyChildren.push(...code([
  "# 从 Docker Hub 拉取并入库（自动识别 docker.io/library/nginx）",
  "xrepo pull nginx:1.25",
  "",
  "# 直连不通时指定镜像源（内网可指向私有代理）",
  "xrepo pull nginx:1.25 --mirror docker.m.daocloud.io",
  "",
  "# 指定平台与私有仓库凭证",
  "xrepo pull ghcr.io/org/img:v1 --platform linux/amd64 \\",
  "  --remote-username user --remote-password token",
  "",
  "# 带 -f 则是另一种语义：从 xrepo 仓库导出归档",
  "xrepo pull library/nginx:1.25 -f out.tar",
]));
bodyChildren.push(h2("4.2 导入与导出"));
bodyChildren.push(body("导入支持两种归档格式：docker save 产物与 OCI Layout 目录的 tar 包，系统自动识别，无需指定格式。导出可按目标环境选择格式：给 docker load 用的 docker-archive，或给 skopeo、containerd 用的 oci-layout。"));
bodyChildren.push(tableCaption("表 4-2 镜像流转命令"));
bodyChildren.push(bizTable(["命令", "说明", "示例"], [16, 34, 50], [
  ["import", "导入镜像归档", "xrepo import -f nginx.tar -r library/nginx -t 1.25"],
  ["export", "导出镜像为归档", "xrepo export library/nginx:1.25 -f nginx.tar --format docker-archive"],
  ["push", "推送镜像：-f 归档入本仓库；双参数推送到外部 Registry", "xrepo push library/myapp:1.0 ghcr.io/org/app:v1"],
  ["pull", "拉取镜像（外部入库 / 带 -f 导出）", "xrepo pull nginx:1.25 ；xrepo pull library/nginx:1.25 -f out.tar"],
]));
bodyChildren.push(...code([
  "# 导入 docker save 产物（自动识别格式）",
  "xrepo import -f nginx.tar -r library/nginx -t 1.25",
  "",
  "# 覆盖已有标签",
  "xrepo import -f nginx.tar -r library/nginx -t 1.25 --overwrite",
  "",
  "# 导出为 docker load 兼容格式，供离线机器使用",
  "xrepo export library/nginx:1.25 -f nginx-out.tar --format docker-archive",
]));
bodyChildren.push(h2("4.3 构建镜像（build）"));
bodyChildren.push(body("按 Dockerfile 构建镜像，对标 docker build。支持 FROM（含多阶段 FROM ... AS）、RUN、COPY、ADD、ENV、WORKDIR、CMD、ENTRYPOINT、USER、LABEL、EXPOSE、ARG。RUN 在隔离的构建环境中执行，写入内容自动打包为镜像层，与运行环境完全一致（相同的 namespace、挂载与安全基线）。构建产物与拉取的镜像共享同一套内容寻址存储，可直接导出为 docker load 兼容格式或推送到外部 Registry。"));
bodyChildren.push(tableCaption("表 4-4 build 命令参数"));
bodyChildren.push(bizTable(["参数", "说明", "示例"], [18, 44, 38], [
  ["-t / --tag", "目标镜像标签，必填", "myapp:1.0"],
  ["-f", "Dockerfile 路径（默认取上下文内 Dockerfile）", "-f docker/Prod.Dockerfile"],
  ["上下文目录", "位置参数，默认当前目录（COPY 的相对根）", "xrepo build -t myapp:1.0 ."],
]));
bodyChildren.push(...code([
  "# 上下文里有 Dockerfile 时一条命令完成",
  "xrepo build -t myapp:1.0 .",
  "",
  "# 构建静态站点镜像并推送到私有 Registry",
  "xrepo build -t myapp:1.0 .",
  "xrepo push library/myapp:1.0 registry.internal:5000/myapp:1.0 \\",
  "  --remote-username admin --remote-password ***",
  "",
  "# 导出给离线机器 docker load",
  "xrepo export library/myapp:1.0 -f myapp.tar --format docker-archive",
]));
bodyChildren.push(callout("构建范围", "build 需要 runtime.driver 为 native（Linux）。Dockerfile 中超出支持范围的指令会明确报错，不会静默忽略——避免产物与预期不符。"));
bodyChildren.push(h2("4.4 查看与搜索"));
bodyChildren.push(tableCaption("表 4-3 镜像查询命令"));
bodyChildren.push(bizTable(["命令", "说明", "示例"], [16, 34, 50], [
  ["ls", "列出仓库或某仓库的标签", "xrepo ls ；xrepo ls library/nginx"],
  ["images", "跨仓库列出全部镜像（对标 docker images）", "xrepo images ；xrepo images --keyword nginx"],
  ["image ls", "同上（docker image 命名空间形式）", "xrepo image ls"],
  ["image history", "查看镜像层清单与各层体积", "xrepo image history library/nginx:1.25"],
  ["image inspect", "查看镜像详情（JSON）", "xrepo image inspect library/nginx:1.25"],
  ["search", "在仓库中搜索镜像（对标 docker search）", "xrepo search nginx"],
  ["inspect", "查看仓库或镜像详情（自动识别容器/仓库）", "xrepo inspect library/nginx ；xrepo inspect web-01"],
  ["repo list", "列出仓库（含标签数、体积、拉取次数）", "xrepo repo list ；xrepo repo list nginx"],
  ["repo tags", "列出某仓库的全部标签", "xrepo repo tags library/nginx"],
  ["repo delete", "删除空仓库", "xrepo repo delete library/nginx --force"],
]));
bodyChildren.push(h2("4.5 标签与删除"));
bodyChildren.push(...code([
  "# 为镜像添加新标签（对标 docker tag），支持跨仓库",
  "xrepo tag library/nginx:1.25 library/nginx:latest",
  "",
  "# 删除镜像标签（对标 docker rmi）",
  "xrepo rmi library/nginx:1.25            # 有确认提示",
  "xrepo rmi library/nginx:1.25 --force    # 跳过确认",
  "",
  "# 删除整个仓库",
  "xrepo rm library/nginx --force",
]));

// ── 第 5 章 容器操作 ──
bodyChildren.push(h1("5. 容器操作"));
bodyChildren.push(h2("5.1 部署容器"));
bodyChildren.push(body("使用 container run（简写 run）部署容器，支持端口映射与 CPU、内存、进程数、磁盘四类资源限制。资源限制由自研引擎通过 cgroups 与存储配额实现，不依赖 Docker。"));
bodyChildren.push(tableCaption("表 5-1 container run 主要参数"));
bodyChildren.push(bizTable(["参数", "说明", "示例取值"], [22, 46, 32], [
  ["--name", "容器名，需唯一", "web-01"],
  ["--port", "端口映射，宿主端口:容器端口，可重复", "8080:80"],
  ["--cpu", "CPU 核数上限，支持小数", "1.5"],
  ["--memory", "内存上限（MB）", "1024"],
  ["--disk", "可写层磁盘上限（MB），需文件系统配额支持", "2048"],
  ["--pids", "最大进程数，防 fork 炸弹", "200"],
  ["--env", "环境变量，可重复", "TZ=Asia/Shanghai"],
  ["--volume", "目录挂载，宿主目录:容器目录", "/data/html:/usr/share/nginx/html"],
  ["--restart", "重启策略", "unless-stopped"],
]));
bodyChildren.push(...code([
  "xrepo container run library/nginx:1.25 \\",
  "  --name web-01 \\",
  "  --port 8080:80 --port 8443:443 \\",
  "  --cpu 2 --memory 1024 --disk 2048 --pids 200 \\",
  "  --env TZ=Asia/Shanghai \\",
  "  --volume /data/html:/usr/share/nginx/html \\",
  "  --restart unless-stopped",
]));
bodyChildren.push(h2("5.2 生命周期管理"));
bodyChildren.push(tableCaption("表 5-2 容器生命周期命令"));
bodyChildren.push(bizTable(["命令", "说明", "示例"], [26, 34, 40], [
  ["container ls", "查看容器列表，--state 过滤", "xrepo container ls --state running"],
  ["container inspect", "查看容器详情", "xrepo container inspect web-01"],
  ["container logs", "查看日志，-f 跟踪", "xrepo container logs web-01 -f"],
  ["container stats", "查看资源占用", "xrepo container stats web-01"],
  ["container start", "启动容器", "xrepo container start web-01"],
  ["container stop", "停止容器", "xrepo container stop web-01"],
  ["container restart", "重启容器", "xrepo container restart web-01"],
  ["container pause", "暂停容器", "xrepo container pause web-01"],
  ["container unpause", "恢复容器", "xrepo container unpause web-01"],
  ["container rm", "删除容器", "xrepo container rm web-01 --force"],
]));
bodyChildren.push(h2("5.3 Docker 对标快捷命令"));
bodyChildren.push(body("为习惯 Docker CLI 的用户，常用容器子命令同时注册为顶层命令，用法与 docker 完全一致。"));
bodyChildren.push(tableCaption("表 5-3 Docker 命令对照"));
bodyChildren.push(bizTable(["Docker 命令", "xrepo 等价命令", "状态"], [30, 34, 36], [
  ["docker images", "xrepo images", "可用"],
  ["docker ps", "xrepo ps", "可用"],
  ["docker search", "xrepo search", "可用"],
  ["docker run", "xrepo run", "可用"],
  ["docker tag", "xrepo tag", "可用"],
  ["docker rmi", "xrepo rmi", "可用"],
  ["docker logs", "xrepo logs", "可用"],
  ["docker stats", "xrepo stats", "可用"],
  ["docker stop / start / restart", "xrepo stop / start / restart", "可用"],
  ["docker pause / unpause", "xrepo pause / unpause", "可用"],
  ["docker exec", "xrepo exec", "可用（部分运行时暂提示不支持）"],
  ["docker system df", "xrepo system df", "可用"],
  ["docker system prune", "xrepo gc", "可用"],
  ["docker save / load", "xrepo export / import", "可用"],
  ["docker info", "xrepo status", "可用"],
]));
bodyChildren.push(...code([
  "# 与 docker 相同的操作习惯",
  "xrepo ps                    # 等价 docker ps",
  "xrepo stop web-01           # 等价 docker stop",
  "xrepo logs -f web-01        # 等价 docker logs -f",
]));

// ── 第 5.4 多容器编排（compose） ──
bodyChildren.push(h2("5.4 多容器编排（compose）"));
bodyChildren.push(body("用 compose 文件一次启动多个联动容器，对标 docker compose 的核心子集。支持 image、command、environment、ports、volumes、depends_on、restart、working_dir、user、container_name；depends_on 按拓扑顺序启动（存在循环依赖会明确报错），down 逆序删除。build、networks、labels、healthcheck、deploy 等键暂不支持，遇到会明确报错而非静默忽略。"));
bodyChildren.push(...code([
  "# 启动编排（项目名用于容器名前缀，默认取当前目录名）",
  "xrepo compose up -f docker-compose.yml -p demo",
  "",
  "# 输出按依赖顺序：",
  "#   [启动] db      → demo-db（running）",
  "#   [启动] cache   → demo-cache（running）",
  "#   [启动] web     → demo-web（running）",
  "",
  "# 停止并删除项目全部容器（逆序：后启动的先删）",
  "xrepo compose down -p demo",
]));
bodyChildren.push(tableCaption("表 5-4 compose 文件支持的键"));
bodyChildren.push(bizTable(["键", "说明", "示例"], [22, 44, 34], [
  ["image", "镜像引用（必填）", "alpine:3.19"],
  ["container_name", "显式容器名（默认 项目名-服务名）", "demo-web"],
  ["command", "启动命令（数组或字符串）", "[\"/bin/sh\", \"-c\", \"echo hi\"]"],
  ["environment", "环境变量列表", "ROLE=web"],
  ["ports", "端口映射", "8080:80"],
  ["volumes", "目录挂载", "/data:/data:ro"],
  ["depends_on", "依赖服务（拓扑排序依据）", "db"],
  ["restart", "重启策略", "unless-stopped"],
  ["working_dir / user", "工作目录 / 运行用户", "/app / 1000:1000"],
]));
bodyChildren.push(callout("网络", "compose 中的服务默认接入 xrepo0 网桥，容器间可用对方容器名所在网段的 IP 互访；端口映射由 nftables 下发。"));

// ── 第 6 章 系统运维 ──
bodyChildren.push(h1("6. 系统运维"));
bodyChildren.push(tableCaption("表 6-1 运维命令"));
bodyChildren.push(bizTable(["命令", "说明", "示例"], [20, 40, 40], [
  ["status", "服务健康、版本与容量概览", "xrepo status"],
  ["doctor", "环境深度自检并给出修复建议", "xrepo doctor"],
  ["system df", "磁盘占用明细（对标 docker system df）", "xrepo system df ；xrepo system df -o json"],
  ["system info", "服务端、运行时与仓库统计汇总", "xrepo system info ；xrepo system info -o json"],
  ["system prune", "清理已退出/已丢失容器与无引用数据", "xrepo system prune --force"],
  ["system gc", "垃圾回收（system 命名空间形式）", "xrepo system gc --retain-hours=-1"],
  ["container prune", "仅清理已退出与已丢失的容器", "xrepo container prune --force"],
  ["image prune", "清理悬空镜像数据", "xrepo image prune --force"],
  ["gc", "垃圾回收无引用数据块", "xrepo gc（预演）；xrepo gc --dry-run=false（执行）"],
  ["audit", "查询操作审计日志", "xrepo audit --action image.push --page-size 10"],
  ["user", "用户管理（服务端 API / CLI；控制台已移除该页）", "xrepo user list；xrepo user create --username dev --password xxx --role developer"],
  ["task", "导入任务查询与监控", "xrepo task list；xrepo task get <任务号>"],
  ["archive", "查看服务端导出归档目录", "xrepo archive ls"],
  ["repo", "仓库管理", "xrepo repo list；xrepo repo get library/nginx"],
]));
bodyChildren.push(...code([
  "# 磁盘回收：先预演确认，再执行",
  "xrepo gc                # 预演：只统计将回收的容量",
  "xrepo gc --dry-run=false",
  "",
  "# 审计：查谁在什么时候推了镜像",
  "xrepo audit --action image.push --operator admin --page 1",
]));

// ── 第 7 章 官方镜像仓库 ──
bodyChildren.push(h1("7. 官方镜像仓库"));
bodyChildren.push(body("平台内置 library 命名空间作为官方镜像仓库，对标 Docker Hub 的 library：首次启动自动创建、对全员公开，导入的官方基础镜像统一存放于此。基础镜像的获取有两条路径：服务端能访问外网时直接用 pull 命令拉取入库（支持镜像源加速），完全离线时用 docker save 归档导入。此外支持标准 OCI Registry 协议，任何容器工具都能把 xrepo 当作普通镜像仓库直接拉取。"));
bodyChildren.push(tableCaption("表 7-1 常用基础镜像导入参考"));
bodyChildren.push(bizTable(["镜像", "用途", "建议标签"], [30, 44, 26], [
  ["alpine:3.19", "最小基础镜像，优先导入", "3.19"],
  ["nginx:1.25", "Web 服务与静态资源", "1.25"],
  ["redis:7.2", "缓存", "7.2"],
  ["mysql:8.0", "数据库", "8.0"],
  ["node:20 / python:3.12", "应用运行时", "20 / 3.12"],
]));
bodyChildren.push(...code([
  "# 方式一：服务端可直接访问外网时，一条命令拉取官方镜像入库",
  "xrepo pull alpine:3.19 --mirror docker.m.daocloud.io",
  "xrepo pull nginx:1.25 --mirror docker.m.daocloud.io",
  "",
  "# 方式二：完全离线场景，在有外网的机器上准备归档再拷入",
  "for image in alpine:3.19 nginx:1.25 redis:7.2; do",
  "  docker pull \"$image\"",
  "  docker save \"$image\" -o \"$(echo $image | tr ':/' '__').tar\"",
  "done",
  "for f in *.tar; do xrepo import -f \"$f\" --overwrite; done",
  "",
  "# 其他工具直接从 xrepo 拉取（标准 Registry 协议）",
  "docker login <xrepo主机>:9090",
  "docker pull <xrepo主机>:9090/library/nginx:1.25",
]));

// ── 第 8 章 容器运行时与资源限制 ──
bodyChildren.push(h1("8. 容器运行时与资源限制"));
bodyChildren.push(h2("8.1 运行时驱动"));
bodyChildren.push(body("容器能力按配置项 runtime.driver 选择后端，三个驱动的操作命令完全一致，可随环境切换。"));
bodyChildren.push(tableCaption("表 8-1 运行时驱动对比"));
bodyChildren.push(bizTable(["驱动", "平台", "依赖", "适用场景"], [14, 18, 30, 38], [
  ["native", "Linux", "无（自研引擎）", "信创服务器首选，无需安装 Docker"],
  ["vm", "macOS", "无（内嵌虚拟机）", "macOS 上运行容器，Docker Desktop 同款路径"],
  ["docker", "任意", "宿主机已装 Docker/Podman", "已有 Docker 环境时复用"],
]));
bodyChildren.push(...code([
  "# /etc/xrepo/config.yaml（Linux 推荐 native）",
  "runtime:",
  "  driver: native",
]));
bodyChildren.push(h2("8.2 资源限制的底层实现"));
bodyChildren.push(tableCaption("表 8-2 资源限制参数与实现"));
bodyChildren.push(bizTable(["参数", "语义", "底层实现"], [18, 34, 48], [
  ["--cpu 1.5", "1.5 个 CPU 核", "cgroup v2 cpu.max（配额/周期），v1 自动回退"],
  ["--memory 1024", "1024MB 内存上限", "memory.max，同时 memory.swap.max=0 禁用 swap"],
  ["--pids 200", "最多 200 个进程", "pids.max，防 fork 炸弹"],
  ["--disk 2048", "可写层 2GB 上限", "文件系统配额；docker 驱动需 overlay2+xfs(pquota)"],
]));
bodyChildren.push(callout("磁盘限制说明", "native 与 vm 驱动暂不支持磁盘配额，设置 --disk 会明确报错而非静默失效；如无强制需求可传 --disk 0 关闭。"));

// ── 第 9 章 macOS 桌面版与内嵌虚拟机 ──
bodyChildren.push(h1("9. macOS 桌面版与内嵌虚拟机"));
bodyChildren.push(h2("9.1 桌面软件特性"));
bodyChildren.push(body("桌面软件打开即用：无登录页，本机模式自动以管理员身份工作；服务只监听 127.0.0.1，不向局域网暴露；窗口大小自动记忆，界面为原生软件风格。镜像仓库功能开箱即用，容器功能由内嵌 Linux 虚拟机提供。"));
bodyChildren.push(h2("9.1.1 界面设计取向"));
bodyChildren.push(body("控制台按「目标简单、架构简单、设计简单、实现简单」设计：每页只呈现数据与动作，不放标语、提示文字与次要标签。若某处信息删掉后不易理解，做法是调整布局而不是补回说明文字。具体约定如下。"));
bodyChildren.push(tableCaption("表 9-0 界面约定"));
bodyChildren.push(bizTable(["约定", "做法"], [30, 70], [
  ["视觉", "白底细线单强调色（靛蓝），图标为 16px 描边 SVG，阴影只给弹窗与菜单，无装饰元素"],
  ["侧栏", "亮色底、9 个入口平铺无分组标题；运行时状态用底部圆点表达，不显示驱动名与版本"],
  ["标题栏", "页面标题 + 服务地址 + 当前用户，无副标题"],
  ["统计条", "仅仓库数与占用空间两项，行内呈现；镜像层与数据块数归运维页"],
  ["状态栏", "仅反馈运行中容器数"],
  ["异常信息", "正常态不占位；仅当容器运行时不可用时展开诊断与修复命令"],
  ["空状态", "陈述事实（如「暂无容器」），动作在工具栏，不做操作教学"],
  ["可访问性", "弹窗焦点管理与键盘交互由 Radix UI 承担；当前导航项带 aria-current"],
  ["交付形态", "控制台编进服务端二进制（go:embed），deb/rpm/launchd/手动 serve 全形态自带界面，无磁盘路径依赖"],
]));
bodyChildren.push(h2("9.2 内嵌虚拟机原理"));
bodyChildren.push(body("macOS 内核不是 Linux，无法原生运行 Linux 容器。xrepo 采用与 Docker Desktop 相同的路径：用 Apple Virtualization.framework 启动一个 Alpine Linux 虚拟机，虚拟机内运行与宿主机同一套代码编译的 xrepo 引擎。宿主机与虚拟机之间通过虚拟机监控器直连通道（virtio-vsock）通信，不依赖 IP 网络与 DHCP，任何 macOS 版本可用；镜像从宿主机仓库经该通道流入虚拟机。首次部署容器时自动准备虚拟机资产（内核、busybox、引擎二进制与模块），此后复用。宿主机目录卷挂载（-v）与镜像构建（build）在虚拟机模式下同样可用：部署或构建前，宿主机目录自动打包同步到虚拟机内（挂载源改写为虚拟机内路径），构建产物经导出回灌宿主机仓库持久保存。"));
bodyChildren.push(tableCaption("表 9-1 虚拟机资产清单"));
bodyChildren.push(bizTable(["资产", "大小", "说明"], [34, 16, 50], [
  ["vmlinuz-virt", "约 10MB", "Alpine Linux 内核（zboot 解包后的裸镜像）"],
  ["busybox.static", "约 1MB", "initramfs 内的基本工具"],
  ["xrepo-agent", "约 13MB", "VM 内运行的 Linux 版 xrepo 引擎"],
  ["initramfs.cpio.gz", "约 6MB", "临时根文件系统（init 脚本 + 模块 + 引擎）"],
  ["*.ko 内核模块", "约 350KB", "熵源、网卡与 vsock 驱动（Alpine 内核为模块形态）"],
]));
bodyChildren.push(callout("内网环境", "无法访问外网时，可将资产预先下载并放入数据目录（桌面版为 ~/Library/Application Support/xrepo-desktop/vm/），或在资产准备前设置环境变量 XREPO_ALPINE_MIRROR 指向内网镜像源，下载器会优先使用。"));
bodyChildren.push(h2("9.3 使用方式"));
bodyChildren.push(...code([
  "# 桌面版默认已配置 vm 驱动，直接部署容器即可",
  "xrepo container run library/nginx:1.25 --name web --port 8080:80",
  "",
  "# 首次部署输出资产准备进度：下载内核 - 下载 busybox - 打包 initramfs",
  "# 冷启动约 10~30 秒（虚拟机启动 + 引擎就绪），之后复用",
]));

// ── 第 10 章 日常维护 ──
bodyChildren.push(h1("10. 日常维护"));
bodyChildren.push(h2("10.1 状态巡检"));
bodyChildren.push(...code([
  "xrepo status    # 服务健康 + 版本 + 容量",
  "xrepo doctor    # 运行时、cgroup、存储驱动深度自检",
  "xrepo audit --action image.push --page-size 10   # 近期导入记录",
]));
bodyChildren.push(h2("10.2 数据备份"));
bodyChildren.push(tableCaption("表 10-1 备份对象与路径"));
bodyChildren.push(bizTable(["内容", "Linux 路径", "macOS 路径"], [30, 36, 34], [
  ["元数据数据库", "/var/lib/xrepo/xrepo.db", "~/Library/Application Support/xrepo-desktop/data/xrepo.db"],
  ["镜像层数据", "/var/lib/xrepo/storage/blobs/", "同级 storage/blobs/"],
  ["配置与密钥", "/etc/xrepo/config.yaml", "应用内设置"],
]));
bodyChildren.push(...code([
  "# 热备份数据库（不停服）",
  "sqlite3 /var/lib/xrepo/xrepo.db \".backup '/backup/xrepo-$(date +%F).db'",
  "# 同步镜像层",
  "rsync -a /var/lib/xrepo/storage/blobs/ /backup/blobs/",
]));
bodyChildren.push(h2("10.3 日志位置"));
bodyChildren.push(tableCaption("表 10-2 日志与查看方式"));
bodyChildren.push(bizTable(["场景", "查看方式"], [40, 60], [
  ["Linux 服务端", "journalctl -u xrepo -f"],
  ["macOS 虚拟机串口", "tail -f ~/Library/Application Support/xrepo-desktop/vm/console.log"],
  ["操作审计", "xrepo audit --keyword gc"],
]));

// ── 第 11 章 故障排查 ──
bodyChildren.push(h1("11. 故障排查"));
bodyChildren.push(tableCaption("表 11-1 常见问题与处理"));
bodyChildren.push(bizTable(["现象", "原因", "处理"], [28, 32, 40], [
  ["command not found: xrepo", "CLI 不在 PATH 中", "安装 CLI 或检查 PATH；新开终端生效"],
  ["连接服务端失败", "服务未启动或地址不对", "执行 xrepo status 确认，或检查端口"],
  ["未登录", "凭证缺失", "执行 xrepo login"],
  ["镜像不存在", "未导入", "先 xrepo import"],
  ["容器功能未启用", "runtime.driver 为 none", "改为 native（Linux）或 vm（macOS）并重启"],
  ["宿主机不支持限制容器磁盘", "存储驱动无配额", "--disk 0 或换 overlay2+xfs"],
  ["容器名已被占用", "重名", "换名或先删除同名容器"],
  ["权限不足", "需要 root", "sudo xrepo serve 或补 CAP_SYS_ADMIN"],
  ["首次部署容器较慢", "正在下载虚拟机资产", "属正常现象；内网可预置资产（见 9.2）"],
]));

// ── 第 12 章 安全基线 ──
bodyChildren.push(h1("12. 安全基线"));
bodyChildren.push(body("以下基线适用于生产与涉密环境，部署验收时应逐项核对。"));
bodyChildren.push(numbered("sec-baseline", "立即修改默认管理员密码：xrepo passwd --old 旧密码 --new 新密码。"));
bodyChildren.push(numbered("sec-baseline", "服务端监听 0.0.0.0 时必须配置防火墙，仅放行业务网段；桌面版默认只监听 127.0.0.1，不应改动。"));
bodyChildren.push(numbered("sec-baseline", "签名密钥（auth.jwtSecret）不少于 32 位并定期轮换；轮换会使所有已签发令牌失效，应安排维护窗口。"));
bodyChildren.push(numbered("sec-baseline", "allowAnonymousPull 保持关闭，拉取需认证；对外分发的镜像统一经 library 官方仓库管理。"));
bodyChildren.push(numbered("sec-baseline", "配置文件权限收紧为 0640；审计日志按等保要求定期导出归档；数据目录（数据库与 blobs）纳入备份计划。"));

// ── 第 13 章 命令速查表 ──
bodyChildren.push(h1("13. 命令速查表"));
bodyChildren.push(body("下表汇总本手册涉及的全部命令，按用途分组，可作为桌面速查卡打印使用。"));
bodyChildren.push(tableCaption("表 13-1 客户端与认证"));
bodyChildren.push(bizTable(["命令", "用途"], [36, 64], [
  ["xrepo login", "登录并保存凭证"],
  ["xrepo logout", "清除凭证"],
  ["xrepo whoami", "查看当前身份"],
  ["xrepo config", "查看客户端配置"],
  ["xrepo passwd", "修改密码"],
  ["xrepo token", "签发脚本与 CI 用的访问令牌"],
  ["xrepo version", "查看版本"],
]));
bodyChildren.push(tableCaption("表 13-2 镜像操作"));
bodyChildren.push(bizTable(["命令", "用途"], [36, 64], [
  ["xrepo import（load）", "导入镜像归档（docker save / OCI Layout），load -i 为 docker 语法别名"],
  ["xrepo export（save）", "导出镜像归档，save 为 docker 语法别名"],
  ["xrepo push", "推送本地归档到仓库"],
  ["xrepo pull", "拉取镜像：无 -f 从 Docker Hub 等外部仓库入库；带 -f 从 xrepo 导出归档"],
  ["xrepo ls", "列出仓库 / 标签"],
  ["xrepo images", "跨仓库列出全部镜像"],
  ["xrepo search", "搜索镜像"],
  ["xrepo inspect", "查看仓库或镜像详情"],
  ["xrepo build", "按 Dockerfile 构建镜像（FROM/COPY/ENV/CMD 等子集）"],
  ["xrepo push", "推送：-f 入本仓库 / 双参数推送到外部 Registry"],
  ["xrepo tag", "为镜像添加标签"],
  ["xrepo rmi", "删除镜像标签"],
  ["xrepo rm", "删除仓库或标签"],
]));
bodyChildren.push(tableCaption("表 13-3 容器操作"));
bodyChildren.push(bizTable(["命令", "用途"], [36, 64], [
  ["xrepo container run（run）", "部署并启动容器；支持 docker 风格尾部命令（run 镜像 -- 命令 参数）与 -p/-v 短参数"],
  ["xrepo container ls（ps）", "查看容器列表"],
  ["xrepo container inspect", "查看容器详情"],
  ["xrepo container logs（logs）", "查看容器日志"],
  ["xrepo container stats（stats）", "查看资源占用"],
  ["xrepo container start（start）", "启动容器"],
  ["xrepo container stop（stop）", "停止容器"],
  ["xrepo container restart（restart）", "重启容器"],
  ["xrepo container pause（pause）", "暂停容器"],
  ["xrepo container unpause（unpause）", "恢复容器"],
  ["xrepo container rm", "删除容器"],
  ["xrepo exec", "在容器内执行命令"],
  ["xrepo compose up/down", "多容器编排（compose 子集）"],
]));
bodyChildren.push(tableCaption("表 13-4 系统运维"));
bodyChildren.push(bizTable(["命令", "用途"], [36, 64], [
  ["xrepo serve", "启动服务端"],
  ["xrepo status", "服务概览"],
  ["xrepo doctor", "环境自检"],
  ["xrepo system df", "磁盘占用明细"],
  ["xrepo gc", "垃圾回收"],
  ["xrepo audit", "审计日志查询"],
  ["xrepo user", "用户管理"],
  ["xrepo repo", "仓库管理"],
  ["xrepo task", "导入任务管理"],
  ["xrepo archive", "查看服务端导出归档"],
  ["xrepo help", "查看全部命令帮助"],
]));

// ── 第 14 章 手册维护约定与版本记录 ──
bodyChildren.push(h1("14. 手册维护约定与版本记录"));
bodyChildren.push(h2("14.1 维护约定"));
bodyChildren.push(body("本手册与 xrepo 命令行同步维护：每当 CLI 新增、变更或废弃命令，必须在合入代码的同一批改动中更新本手册，保持「命令即文档」。手册源文件与生成脚本随代码库一同管理，位置如下。"));
bodyChildren.push(tableCaption("表 14-1 手册文件清单"));
bodyChildren.push(bizTable(["文件", "说明"], [44, 56], [
  ["docs/xrepo-操作手册.docx", "最终交付物，由脚本生成，不手工编辑"],
  ["docs/manual/generate.js", "生成脚本，命令变更时修改对应章节内容"],
  ["docs/manual/package.json", "脚本依赖声明（docx 包）"],
]));
bodyChildren.push(h2("14.2 更新步骤"));
bodyChildren.push(numbered("maint-steps", "在 generate.js 中找到命令对应的章节表格，增、改或删除对应行；新命令需要新建条目时，按命令所属分组放入第 3 至第 6 章与第 13 章速查表。"));
bodyChildren.push(numbered("maint-steps", "在本章「版本记录」表格顶部新增一行：日期、文档版本号递增、xrepo 版本、变更摘要（写明新增或变更的命令名）。"));
bodyChildren.push(numbered("maint-steps", "运行 cd docs/manual && bun run generate.js 重新生成文档。"));
bodyChildren.push(numbered("maint-steps", "在 Word 或 WPS 中打开核对目录页码（右键目录 - 更新域），确认无排版异常后提交。"));
bodyChildren.push(h2("14.3 版本记录"));
bodyChildren.push(tableCaption("表 14-2 版本记录"));
bodyChildren.push(bizTable(["日期", "文档版本", "xrepo 版本", "变更摘要"], [16, 14, 16, 54], [
  ["2026-11-30", "V1.14", "1.0.0", "控制台前端迁移 React + TypeScript + Tailwind CSS v4：UI 原语按 shadcn 模式基于 Radix UI 封装入库，数据层 TanStack Query，会话 Zustand，图标 lucide-react，toast sonner；功能与旧版 vanilla 单文件完全对齐（八视图/部署弹窗/GC/导入上传/快捷键/深链），构建仍编进二进制全形态自带；打包脚本集成前端构建并同步桌面版"],
  ["2026-11-22", "V1.13", "1.0.0", "控制台移除用户管理页：本机模式（localNoAuth）与单管理员场景无需账号管理，侧栏入口、用户列表、新建用户弹窗及全部关联脚本删除；服务端 /api/v1/users 接口与 CLI user 命令保留（多用户 Registry 场景仍可用，审计日志继续记录操作人）；快捷键 Ctrl+1..5 重排为 仓库/容器/导入导出/运维/审计"],
  ["2026-11-22", "V1.12", "1.0.0", "控制台样式推翻重做：全新设计系统（白底细线、靛蓝单强调色、16px 描边 SVG 图标替代字符图标、亮色侧栏、hairline 表格）；控制台编进服务端二进制（go:embed），修复 deb/rpm 安装后无界面与 launchd 启动时界面 404（旧实现依赖工作目录查找磁盘文件）；部署弹窗精简字段文案，格式提示移入 placeholder；清理已失效的镜像下拉死引用（ctImageSelect，此前点击部署按钮必抛 JS 错误）"],
  ["2026-11-17", "V1.11", "1.0.0", "控制台界面精简（Linear/备忘录式）：删除品牌副标题、侧栏三分组标题、各页副标题与面板说明文字、重复的面板标题；统计条 4 项收敛为 2 项，状态栏去重；容器页运行时信息表改为仅异常时展开，仓库详情的 CLI 命令改为标题栏「复制拉取命令」动作，导入页删除与工具栏重复的按钮；修复设置页引用未定义 CSS 变量（--line/--muted/--mono）导致边框与等宽字体未生效；全部表头补 scope、导航补 aria-current"],
  ["2026-11-17", "V1.10", "1.0.0", "命令命名空间补齐：image（ls/rm/prune/inspect/tag/pull/push/history，新增 GET /repositories/*/tags/:tag/layers 层清单接口）、system（df/prune/info/gc）、repo（list/tags/delete）；prune 覆盖「已丢失」容器状态、container prune 补路由；镜像实际大小口径统一——修复解压测量在下载前执行导致恒为 0 的缺陷，仓库统计改按标签实际体积汇总，images/repo list/repo tags 三处口径一致"],
  ["2026-11-16", "V1.9", "1.0.0", "VM 模式能力补全：宿主机卷目录同步（-v 在虚拟机模式可用，挂载源自动改写）、镜像构建分发（上下文同步→基础镜像预导入→VM 内构建→产物回灌宿主机仓库）、inspect 按 docker 语义自动识别容器/仓库；缺陷修复：短名镜像解析（alpine:3.19 自动归一 library/）、exec setns 系统调用号（arm64）、容器根目录与 /dev 设备权限（非 root 进程可正常读文件，nginx 不再需要 user root 变通）、服务重启不再误杀虚拟机、构建产物 manifest 补齐描述符 Size、镜像层隐式父目录统一 0755"],
  ["2026-11-08", "V1.8", "1.0.0", "Docker CLI 全套对标：ps(-a/-q/-n/-l/默认仅运行中/列序对齐 docker)、rm(容器感知分发+-f)、rmi(-f+按镜像短 ID 删除)、run(-d/--rm/-i/-t/-q/--entrypoint)、exec(setns 进入容器 namespace 执行，-u/-w/-e)、top、rename、wait、port、kill、container/image/system prune、login(-p+位置参数)、version(Client/Server 两段式)；镜像大小修正（从 manifest 层+配置体积之和计算）；拉取进度 SSE 流式输出"],
  ["2026-11-08", "V1.7", "1.0.0", "M3 补全：RUN 指令（复用运行时 rootfs 准备与容器 init，写入自动成层，含 whiteout 规范转换）与多阶段构建（FROM ... AS，复用前一阶段层链与配置）；实测 RUN 写入文件与 ENV 在运行期全部生效"],
  ["2026-11-08", "V1.6", "1.0.0", "M4 桌面端对齐 Docker Desktop（新增卷/网络/设置页）；M6 安全基线（capabilities 白名单 + no_new_privs，CapEff 由全开裁剪为 a8046dff，容器功能不受影响）；全部安装包重打（DMG + 离线包 ×2 + deb/rpm ×2）"],
  ["2026-11-08", "V1.5", "1.0.0", "M2/M6 网络与编排：自研 bridge 网络（xrepo0 网桥 + 每容器 veth + IP 分配 + nftables MASQUERADE 出站与 DNAT 端口映射，容器间互访实测通过）；compose 子集（多容器编排，depends_on 拓扑排序，三容器联动验收通过）"],
  ["2026-11-08", "V1.4", "1.0.0", "M3 镜像生态完成：新增 build 命令（Dockerfile 子集：FROM/COPY/ADD/ENV/WORKDIR/CMD/ENTRYPOINT/USER/LABEL/EXPOSE/ARG，产物共享内容寻址存储）、push 支持推送到外部 Registry（v2 上传会话 + push scope 鉴权）；信创打包产出 deb/rpm（amd64/arm64），loong64 待 sqlite 升级"],
  ["2026-11-07", "V1.3", "1.0.0", "M2 网络与资源（第一批）：-v 卷挂载（VM 内绑定挂载，卷源目录自动创建）、-p 端口发布（宿主→vsock 复用通道→容器，VM 内 host 网络模式）、load/save 命令别名与 -i 短参数、start/stop 幂等；实验项：宿主访问容器端口的复用通道最后一环（guest 侧 Accept 唤醒）待续"],
  ["2026-11-07", "V1.2", "1.0.0", "镜像拉取升级为多源容错（官方直连 + 内置公共镜像源自动切换，--mirror 可钉死私有代理）；容器运行全面打通：macOS 服务端启用内嵌虚拟机驱动（xrepo serve 直接部署容器）、镜像经虚拟机直连通道流入虚拟机、run 命令支持 Docker 风格尾部命令（run 镜像 -- 命令 参数）、start/stop 幂等语义对标 Docker"],
  ["2026-11-07", "V1.1", "1.0.0", "pull 命令升级为双语义：新增从 Docker Hub 及任意 OCI 兼容仓库直接拉取入库（--mirror 指定镜像源、--platform 选平台、--remote-username/--remote-password 私仓凭证），带 -f 保留原导出行为；新增服务端接口 /api/v1/images/remote-pull 与内部包 internal/remote（Registry V2 客户端）"],
  ["2026-11-07", "V1.0", "1.0.0", "初版发布：覆盖安装部署、客户端配置、镜像操作、容器操作、系统运维、官方镜像仓库、运行时与资源限制、macOS 桌面版与内嵌虚拟机，共 7 组 40 余条命令（含 Docker 对标命令 images、search、tag、rmi、exec、system df 等）"],
]));

// ─────────────────────────────────────────────
// 文档组装（三节：封面 / 目录 / 正文）
// ─────────────────────────────────────────────

const pgSize = { width: 11906, height: 16838 };
const pgMargin = { top: 1440, bottom: 1440, left: 1701, right: 1417 };

function pageNumFooter() {
  return new Footer({
    children: [new Paragraph({
      alignment: AlignmentType.CENTER,
      children: [new TextRun({ children: [PageNumber.CURRENT], size: 18, color: P.secondary, font: { ascii: "Calibri" } })],
    })],
  });
}

function docHeader() {
  return new Header({
    children: [new Paragraph({
      alignment: AlignmentType.RIGHT,
      border: { bottom: { style: BorderStyle.SINGLE, size: 2, color: P.innerLine, space: 4 } },
      children: [new TextRun({ text: "xrepo 操作手册", size: 16, color: P.secondary, font: { ascii: "Calibri", eastAsia: "Hiragino Sans GB" } })],
    })],
  });
}

const doc = new Document({
  creator: "xrepo 团队",
  title: "xrepo 操作手册",
  description: "信创容器镜像仓库与容器运行平台操作手册",
  styles: {
    default: {
      document: {
        run: { font: { ascii: "Calibri", eastAsia: "Hiragino Sans GB" }, size: 24, color: P.body },
        paragraph: { spacing: { line: 312 } },
      },
      heading1: {
        run: { font: { ascii: "Calibri", eastAsia: "Hiragino Sans GB" }, size: 32, bold: true, color: P.heading },
        paragraph: { spacing: { before: 400, after: 200, line: 380 }, outlineLevel: 0 },
      },
      heading2: {
        run: { font: { ascii: "Calibri", eastAsia: "Hiragino Sans GB" }, size: 28, bold: true, color: P.heading },
        paragraph: { spacing: { before: 280, after: 140, line: 340 }, outlineLevel: 1 },
      },
    },
  },
  numbering: {
    config: [
      {
        reference: "sec-baseline",
        levels: [{
          level: 0, format: LevelFormat.DECIMAL, text: "%1.", alignment: AlignmentType.LEFT,
          style: { paragraph: { indent: { left: 620, hanging: 360 } } },
        }],
      },
      {
        reference: "maint-steps",
        levels: [{
          level: 0, format: LevelFormat.DECIMAL, text: "%1.", alignment: AlignmentType.LEFT,
          style: { paragraph: { indent: { left: 620, hanging: 360 } } },
        }],
      },
    ],
  },
  sections: [
    // 第 1 节：封面（无页码、无页眉页脚）
    {
      properties: {
        page: { size: pgSize, margin: { top: 0, bottom: 0, left: 0, right: 0 } },
      },
      children: buildCoverR1({
        title: "xrepo 操作手册",
        subtitle: "信创容器镜像仓库与容器运行平台",
        englishLabel: "XREPO OPERATION MANUAL",
        metaLines: [
          "适用版本：xrepo 1.0.0",
          "文档版本：V1.14（2026-11-30）",
          "维护约定：命令变更后须同步更新本手册",
        ],
        footerLeft: "xrepo 开源项目",
        footerRight: "内部资料 · 按需分发",
      }),
    },
    // 第 2 节：目录（罗马页码）
    {
      properties: {
        type: SectionType.NEXT_PAGE,
        page: { size: pgSize, margin: pgMargin, pageNumbers: { start: 1, formatType: NumberFormat.UPPER_ROMAN } },
      },
      footers: { default: pageNumFooter() },
      children: [
        new Paragraph({
          alignment: AlignmentType.CENTER,
          spacing: { before: 480, after: 360 },
          children: [new TextRun({ text: "目  录", bold: true, size: 32, color: P.heading, font: { eastAsia: "Hiragino Sans GB", ascii: "Calibri" } })],
        }),
        new TableOfContents("Table of Contents", { hyperlink: true, headingStyleRange: "1-2" }),
        new Paragraph({
          spacing: { before: 200 },
          children: [new TextRun({
            text: "注：本目录由域代码生成。编辑文档后请在目录上点击右键并选择「更新域」，以刷新页码。",
            italics: true, size: 18, color: "888888", font: { ascii: "Calibri", eastAsia: "Hiragino Sans GB" },
          })],
        }),
      ],
    },
    // 第 3 节：正文（阿拉伯页码，从 1 起）
    {
      properties: {
        type: SectionType.NEXT_PAGE,
        page: { size: pgSize, margin: pgMargin, pageNumbers: { start: 1, formatType: NumberFormat.DECIMAL } },
      },
      headers: { default: docHeader() },
      footers: { default: pageNumFooter() },
      children: bodyChildren,
    },
  ],
});

Packer.toBuffer(doc).then((buf) => {
  const out = process.argv[2] || "../xrepo-操作手册.docx";
  fs.writeFileSync(out, buf);
  console.log("已生成：" + out + "（" + Math.round(buf.length / 1024) + " KB）");
});
