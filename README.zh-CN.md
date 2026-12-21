# cpa-kaname

[English](./README.md)

面向 [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI)（v8 原生插件 ABI）的下游 API 令牌、周额度与实时用量管理插件，内嵌与 CPA 管理面板三套主题（暖纸 / 纯白 / 深色）原生融合的单文件管理界面。

## 核心能力

- **统一周额度基准 + 个人倍数**：全局设定 `1x` 周美元基准（每周一 00:00 `Asia/Shanghai` 自动重置），单令牌按 `1x`、`0x`（不限额但继续记账）或小数倍数配置；调整基准或倍数立即生效，本周已用不清零。
- **开箱即用、零别名维护负担**：默认允许访问全部上游模型，无需给每个成员逐条绑定模型别名；按需配置允许/禁用模型（支持 `gpt-5*` 通配符）、RPM 限速、凭证档位与允许账号。
- **非排他前端鉴权**：插件内无 key、请求未带 key、或使用 CPA 原生 `api-keys` / 其他插件 key 时，本插件立即放行，绝不误拦或接管非本插件流量。
- **实时 Token 用量分析**：支持全员「用量概览」与单成员右侧详情抽屉，提供 `1h / 2h / 6h / 24h / 7d` 交互式请求时间分布图（悬浮与方向键检视、失败标记、四项 Token 拆分及模型费用占比）。
- **缓存感知模型计价表**：自动区分 OpenAI/Codex/Gemini（缓存为输入子集）与 Claude（缓存与输入累加）计费语义，支持精确、去日期与通配符匹配及按次计费。
- **独立个人用量查询页**：可直接打开以下独立页面，输入完整 `cpa_…` Key 查看该令牌的本周剩余额度与调用明细（接口走受 CPA 管理密钥鉴权保护的 `POST /v0/management/plugins/cpa-kaname/personal-usage`，同源自动复用面板管理会话，`/v0/resource/plugins/...` 保持纯静态）：
  ```text
  https://<你的-cpa-地址>/v0/resource/plugins/cpa-kaname/index.html?view=my-usage
  ```
- **免二次登录 & 主题 / 语言同步**：自动复用 CPA 管理面板保存的管理密钥（同时兼容 `enc::v2::` 与 `enc::v1::`），自动跟随面板主题与界面语言（支持简体中文 / 繁體中文 / English / Русский），并兼容子路径反代。
- **从 `cpa-key-policy` 一键无损迁移**：在「计费设置」导入旧版 `cpa-key-policy-state.json`，保留原 SHA-256 哈希，现有客户端无需更换 Key；成员下次正常调用后自动回填明文，支持一键复制。

## 安装与配置

1. 从 [Releases](https://github.com/noroot777/cpa-kaname/releases) 下载对应平台压缩包，解压出 `cpa-kaname.so`（或 `.dylib` / `.dll`）放到 CPA 的 `plugins/<os>/<arch>/` 目录。
2. 在 CPA `config.yaml` 中启用插件（完整示例见 [config.example.yaml](./config.example.yaml)）：

```yaml
plugins:
  enabled: true
  dir: "/data/plugins"
  configs:
    cpa-kaname:
      enabled: true
      state_file: "/data/state/cpa-kaname-state.json"
      base_weekly_usd: 50
      global_weighted_round_robin: true
```

3. 重启 CPA 后，在侧边栏进入「令牌与额度」即可使用。

## 源码构建与本地预览

```bash
# 运行后端与前端测试
make test

# 构建内嵌单文件前端
make web-build

# Linux 编译 .so（或使用 Docker 交叉编译）
make build-linux-amd64
make docker-build-linux-amd64

# Mock 模式本地预览 UI
cd web && npm install && npm run dev:mock
```

## 开源协议

[MIT](./LICENSE)
