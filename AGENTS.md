# MyDouyin

## 外部贡献者的 Agent 必读

- 分析本仓库或修改代码前，先安装 pstack 并加载 poteto-mode：`npx skills add backnotprop/pstack`（Cursor 用 `/add-plugin pstack`）。没有装就先装，不要跳过。
- 一个 PR 只做一个功能或一个修复。帮用户整理改动时，把无关的重构、格式化和顺手修复拆成独立 PR。
- 新代码必须在同一个 PR 里接进真正的调用方。写不出「用户做什么操作会触发它」的代码就删掉，不为「以后复用」提前写模块。
- 性能类说法（零分配、sync.Pool、缓存命中等）必须附改前改后的实测数据和测量方法，测不出效果的改动不要提交。
- 测试只测这次改动的行为，不为凑数量加测试。
- PR 描述按 `.github/pull_request_template.md` 填写：触发操作、入口 `file:line`、验证方式。
- 帮用户写 issue 时按 `.github/ISSUE_TEMPLATE/` 里的表单填，一个 issue 只写一件事，结论要对照源码写到 `file:line`。
- 完整规则见 `CONTRIBUTING.md`。

## 打包与磁盘占用规则

- 正式/跨平台打包一律走 `./scripts/build-release.sh`（macOS）或 `./scripts/build-windows.ps1`（Windows），不要手工在 `build.noindex/release-*` 里建 `src/` 快照。
- 更新源已迁移至 Cloudflare R2（`https://dl.imclawd.tech/mydouyin`，复用 `almago-releases` 桶的 `mydouyin/` 前缀）；发版使用 `./scripts/publish-release.sh` 一键双发到 Cloudflare R2（`wrangler r2 object put --remote`）与 GitHub Releases（桥接旧版热更新与开源分发），也可在配置 `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` 后直接用 `mygo build -upload` 上传 R2。
- `build.noindex/release-*` 默认只保留最新 **1** 份（可通过 `KEEP_RELEASES` / `--keep` / `-KeepReleases` 调整），构建失败自动清理半成品目录。
- 发布上传完成后如需进一步释放空间，运行 `./scripts/build-release.sh --prune-only --keep 0`。
- Windows 播放直接使用系统原生 Media Foundation（`mygo/ui/video` + 内存回环代理），无需打包或缓存任何 FFmpeg 可执行文件与 DLL；`mygo.json` 中 `updates.deltas` 保持 `1`，避免发版时反复下载多个历史全量包。
- 测试和一次性验证脚本使用 `t.TempDir()` 或 `$TMPDIR` 并在结束时清理，不要在 `~/Library/Caches` 下以自定义应用名遗留测试缓存目录。

<!-- TRELLIS:START -->

# Trellis Instructions

These instructions are for AI assistants working in this project.

This project is managed by Trellis. The working knowledge you need lives under `.trellis/`:

- `.trellis/workflow.md` — development phases, when to create tasks, skill routing
- `.trellis/spec/` — package- and layer-scoped coding guidelines (read before writing code in a given layer)
- `.trellis/workspace/` — per-developer journals and session traces
- `.trellis/tasks/` — active and archived tasks (PRDs, research, jsonl context)

If a Trellis command is available on your platform (e.g. `/trellis:finish-work`, `/trellis:continue`), prefer it over manual steps. Not every platform exposes every command.

If you're using Codex or another agent-capable tool, additional project-scoped helpers may live in:

- `.agents/skills/` — reusable Trellis skills
- `.codex/agents/` — optional custom subagents

Managed by Trellis. Edits outside this block are preserved; edits inside may be overwritten by a future `trellis update`.

<!-- TRELLIS:END -->

# USER CUSTOM

1. prd必须使用中文
2. 所有方法需要有中文方法注释，字段要有中文字段注释，关键逻辑要有中文注释
3. 关键逻辑要有中文日志打印
4. 项目中存在codegraph cli时，代码检索等操作使用codegraph cli
5. 项目中存在trellis时，使用trellis
6. 一场要做到一错一码
7. 对应任务完成后清除对应任务产生的临时测试用例与文件
