# Android 与 iOS 手动构建

将 `.github/workflows/mobile-build.yml` 推送到仓库默认分支后，打开 **Actions → Mobile Build → Run workflow**，选择分支和目标。构建结束后，在运行页面的 **Artifacts** 下载 `MyDouyin-mobile-<目标>-<运行编号>`。此工作流支持手动触发和 App Build 调用，不发布到商店、GitHub Releases 或 R2。

也可在 **Actions → App Build → Run workflow** 的 `target` 下拉框选择 `android`、`ios-simulator` 或 `ios`。该入口复用本工作流，使用相同签名 Secrets 和制品名称。App Build 的 `all` 仍只构建桌面平台，Mobile Build 的 `all` 构建下表中的两个移动验证目标。

| target | 制品与用途 | 签名要求 |
| --- | --- | --- |
| `all`（默认） | 分别运行 `android` 和 `ios-simulator` | 无需 Secrets |
| `android` | APK 侧载安装包、AAB 应用包，包含 arm64-v8a、armeabi-v7a 与 x86_64 | 默认测试密钥签名，可选正式密钥 |
| `ios-simulator` | 保留应用执行权限的 `.tar.gz`，解压后得到 `.app` | 无需开发者证书，只能用于对应架构的 iOS 模拟器 |
| `ios` | 签名真机 `.ipa` | 必须配置 Apple 证书、描述文件及团队 ID |

Android 最低版本为 Android 8.0（API 26），iOS 最低版本为 iOS 17。流水线使用 macOS runner、`go.mod` 指定的 Go、JDK 17、Android SDK 36、Build Tools 35.0.0/36.0.0 与 NDK r28c（28.2.13676358）。固定 mygo 宿主的 AGP 默认使用 Build Tools 35.0.0。iOS 使用 runner 自带 Xcode。模拟器架构跟随 macOS runner，不能把模拟器 `.app` 安装到 iPhone。

所有目标调用 `scripts/build-release.sh`，以所选分支的已提交 Git 快照构建。输出位于 `build.noindex/release-*`，默认只保留最新一份，失败会删除半成品。下载中包含 `SOURCE_COMMIT` 和 `SHA256SUMS`，产物保留 14 天。解压下载包并保留目录结构，在 `SOURCE_COMMIT` 所在的发布根目录执行 `shasum -a 256 -c SHA256SUMS`。移动校验条目包含 `android/`、`ios-simulator/` 或 `ios-arm64/` 子目录，可直接校验下载结果。

Android 通过项目的 `internal/mobilepolicy` 原生模块合并 Network Security Config，只为回环地址 `127.0.0.1`、`localhost` 与 `::1` 放行明文 HTTP，供应用内媒体代理使用。iOS 在 `mygo.json` 声明本地网络与媒体 ATS 策略。这些设置属于应用源码，直接运行 `go tool mygo build` 或 `go tool mygo dev` 时也会生效。

手机端复用现有来源的导航、搜索和业务逻辑，视频由系统原生播放器展示。当前移动宿主尚不支持系统小窗、视频截图和离线像素/PCM 解码；相关操作会返回能力提示。生成制品后仍需在目标设备验证播放、后台恢复及系统中断。

## Android 正式签名

默认构建的 APK/AAB 使用 mygo 宿主的测试密钥，适合开发验证，不适合 Google Play 发布。不同临时 runner 的测试密钥可能不同，更新已安装测试包时可能需要先卸载。需要稳定更新身份或商店上传时，在仓库 **Settings → Secrets and variables → Actions** 配置以下 Secrets。

| Secret | 内容 |
| --- | --- |
| `ANDROID_KEYSTORE_BASE64` | 上传签名密钥库文件的 Base64 内容 |
| `ANDROID_KEYSTORE_PASSWORD` | 密钥库密码 |
| `ANDROID_KEY_ALIAS` | 密钥别名 |
| `ANDROID_KEY_PASSWORD` | 可选，密钥密码；省略时使用密钥库密码 |

正式签名前三项必须同时配置。仅配置一部分时工作流失败，不退回测试签名。Base64 可用 `base64 < upload.keystore | tr -d '\n'` 生成。密钥只解码到 `runtime/signing/`，脚本只在临时源码快照中注入路径，不将密钥、密码或生成的配置上传。

## iOS 真机 IPA

选择 `ios` 目标后，`ios-distribution` 可选 `ad-hoc`（默认）、`development`、`app-store` 或 `enterprise`，必须与描述文件类型匹配。前两种只能安装到描述文件授权的设备；`app-store` 用于 App Store Connect/TestFlight 上传，不能直接侧载。工作流只生成 IPA，不执行上传。

| Secret | 内容 |
| --- | --- |
| `IOS_CERTIFICATE_P12_BASE64` | 含私钥的 Apple 签名证书 `.p12` 的 Base64 内容 |
| `IOS_CERTIFICATE_PASSWORD` | `.p12` 导出密码。无密码证书可不配置，传入空密码 |
| `IOS_PROVISIONING_PROFILE_BASE64` | `.mobileprovision` 文件的 Base64 内容 |
| `IOS_TEAM_ID` | Apple Developer 团队 ID |

证书和描述文件须授权应用标识 `dev.margbug.mydouyin`，且证书有效、包含私钥。mygo 在编译前校验描述文件与证书是否匹配。证书、描述文件或团队 ID 缺少任一项时工作流直接失败。密码为空合法，密码不正确时证书导入失败。证书导入本次 job 的临时钥匙串；无论构建成功或失败，清理步骤都会恢复钥匙串搜索列表，删除临时钥匙串及签名文件。

## 本地构建与验证

Android 安装 JDK 17、SDK/NDK 并配置 `JAVA_HOME`、`ANDROID_HOME`、`ANDROID_NDK_HOME` 后运行：

```bash
./scripts/build-release.sh --platform android --keep 1
```

macOS 安装 Xcode 后运行：

```bash
./scripts/build-release.sh --platform ios/simulator --keep 1
```

本地真机签名可以使用 `mygo.json` 中已有的 `ios` 配置及钥匙串证书，也可通过 `MYGO_IOS_TEAM`、`MYGO_IOS_PROFILE`、`MYGO_IOS_DISTRIBUTION` 向临时快照注入配置。Android 正式签名对应 `MYGO_ANDROID_KEYSTORE`、`MYGO_ANDROID_KEY_ALIAS`、`MYGO_ANDROID_KEYSTORE_PASSWORD`，以及可选 `MYGO_ANDROID_KEY_PASSWORD`。不要将密钥或证书提交到 Git。

修改尚未提交时，正式脚本仍构建 `HEAD`。开发调试可使用 `go tool mygo dev -platform android` 或 `go tool mygo dev -platform ios`。解压模拟器制品后，可用 `xcrun simctl install booted MyDouyin.app` 安装到已启动且架构匹配的模拟器。

静态检查使用 `actionlint .github/workflows/mobile-build.yml`、`bash -n scripts/build-release.sh`、`scripts/test-build-release.sh`。静态检查不能代替 Android 安装测试及 macOS 上的 iOS 模拟器运行和真机签名验证；首次手动运行应确认制品可安装并能启动播放。
