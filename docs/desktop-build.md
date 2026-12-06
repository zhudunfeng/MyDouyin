# 手动构建应用

1. 将 `.github/workflows/desktop-build.yml` 推送到仓库默认分支。
2. 打开 GitHub 仓库的 **Actions → App Build → Run workflow**。
3. 选择待构建的分支和 `target`，点击 **Run workflow**。
4. 等待构建完成，在本次运行页面的 **Artifacts** 中下载 `MyDouyin-desktop-<target>-<运行编号>` 或 `MyDouyin-mobile-<target>-<运行编号>`。

工作流仅配置 `workflow_dispatch`。提交代码、创建 PR、推送标签和定时任务都不会触发此工作流。

| target | 构建产物 |
| --- | --- |
| `all`（默认） | 全部桌面目标，即两个 macOS、Windows 和 Linux 目标 |
| `darwin-arm64` | Apple Silicon Mac 的 `.dmg` |
| `darwin-amd64` | Intel Mac 的 `.dmg` |
| `windows-amd64` | Windows x64 安装程序和 `.exe` |
| `linux-amd64` | Linux x64 的 `.tar.gz`、`.deb`、`.rpm` 和 `PKGBUILD` |
| `android` | 手机 APK 和 AAB，默认测试签名 |
| `ios-simulator` | iOS 模拟器 `.app` 的 `.tar.gz`，无需开发者证书 |
| `ios` | iOS 真机 `.ipa`，必须配置 Apple 签名 Secrets |

选择 `ios` 时，`ios-distribution` 用于指定真机分发方式，默认 `ad-hoc`。移动目标复用 `Mobile Build` 的依赖、签名、打包和上传步骤。签名 Secrets 和设备要求见 [Android 与 iOS 手动构建](mobile-build.md)。需要同时构建 Android 和 iOS 模拟器时，使用 **Mobile Build** 的 `all` 目标。

工作流使用 `go.mod` 指定的 Go 版本，在 macOS runner 上调用 `scripts/build-release.sh`。构建以所选分支的提交快照为源码；`SOURCE_COMMIT` 记录完整提交号，`SHA256SUMS` 提供构建文件的校验和。产物保留 14 天。

需要生成已签名的自动更新归档、差分包和清单时，在 **Settings → Secrets and variables → Actions** 添加 `MYGO_UPDATER_PRIVATE_KEY`，值为与 `mygo.json` 中 `updates.publicKey` 配对的私钥内容。无需配置此 secret 也能构建普通安装包。macOS 使用临时签名，未做 Apple Developer ID 签名或公证。

此工作流只构建和上传 Actions artifacts。发布到 GitHub Releases 或 Cloudflare R2 继续使用 `scripts/publish-release.sh`。临时源码快照和 Go 缓存位于 `runtime/`，正式产物位于 `build.noindex/release-*`。

本地校验使用 `actionlint .github/workflows/desktop-build.yml` 和 `scripts/test-build-release.sh`。DMG 制作与 macOS 签名需要在 GitHub Actions 的 macOS runner 上实际验证。
