#!/usr/bin/env python3
"""为正式发布的临时源码配置移动签名，并整理可下载的移动制品。"""

import hashlib
import json
import os
from pathlib import Path
import plistlib
import sys
import tarfile
from xml.parsers.expat import ExpatError


def fail(code, message):
    """输出独立错误码并终止移动打包，避免缺少制品仍报告成功。"""
    raise SystemExit(f"[{code}] {message}")


def configure(root, targets):
    """只在临时源码快照中注入所选平台的签名路径，不修改工作区配置。"""
    path = root / "mygo.json"
    config = json.loads(path.read_text(encoding="utf-8"))
    changed = False
    if any(t == "android" or t.startswith("android/") for t in targets):
        keystore = os.environ.get("MYGO_ANDROID_KEYSTORE", "")
        alias = os.environ.get("MYGO_ANDROID_KEY_ALIAS", "")
        if keystore or alias:
            if not keystore or not alias:
                fail("MOBILE_RELEASE_001", "Android 正式签名需要同时提供密钥库路径和别名。")
            if not Path(keystore).is_file():
                fail("MOBILE_RELEASE_002", "Android 签名密钥库不存在。")
            if not os.environ.get("MYGO_ANDROID_KEYSTORE_PASSWORD"):
                fail("MOBILE_RELEASE_003", "Android 签名密钥库密码为空。")
            config.setdefault("android", {}).update(keystore=str(Path(keystore).resolve()), keyAlias=alias)
            changed = True
            print("已为临时源码配置 Android 正式签名。")
        else:
            print("Android 未提供正式密钥，使用 mygo 默认测试签名构建。")
    if "ios" in targets or "ios/arm64" in targets:
        team = os.environ.get("MYGO_IOS_TEAM", "")
        profile = os.environ.get("MYGO_IOS_PROFILE", "")
        distribution = os.environ.get("MYGO_IOS_DISTRIBUTION", "")
        if team or profile or distribution:
            if not team or not profile:
                fail("MOBILE_RELEASE_004", "iOS 真机签名需要同时提供团队 ID 和描述文件路径。")
            if not Path(profile).is_file():
                fail("MOBILE_RELEASE_005", "iOS 签名描述文件不存在。")
            if distribution not in {"app-store", "ad-hoc", "development", "enterprise"}:
                fail("MOBILE_RELEASE_006", "iOS 分发类型必须为 app-store、ad-hoc、development 或 enterprise。")
            config.setdefault("ios", {}).update(team=team, provisioningProfile=str(Path(profile).resolve()), distribution=distribution)
            changed = True
            print("已为临时源码配置 iOS 真机签名。")
    if changed:
        path.write_text(json.dumps(config, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")


def require_artifact(directory, pattern, code):
    """要求所选平台真实生成一个非空制品，避免上传校验文件掩盖打包失败。"""
    files = list(directory.glob(pattern))
    if len(files) != 1 or not files[0].is_file() or files[0].stat().st_size == 0:
        fail(code, f"移动制品缺失、为空或数量不唯一：{directory.name}/{pattern}")
    return files[0]


def finalize(root, targets):
    """归档模拟器应用并将可上传移动制品加入发布目录校验和。"""
    artifacts = []
    if any(t == "android" or t.startswith("android/") for t in targets):
        artifacts.append(require_artifact(root / "android", "*.apk", "MOBILE_RELEASE_007"))
        artifacts.append(require_artifact(root / "android", "*.aab", "MOBILE_RELEASE_008"))
    if "ios" in targets or "ios/arm64" in targets:
        artifacts.append(require_artifact(root / "ios-arm64", "*.ipa", "MOBILE_RELEASE_009"))
    if "ios/simulator" in targets:
        directory = root / "ios-simulator"
        bundles = list(directory.glob("*.app"))
        if len(bundles) != 1 or not bundles[0].is_dir():
            fail("MOBILE_RELEASE_010", "未生成唯一的 iOS 模拟器应用目录。")
        bundle = bundles[0]
        info = bundle / "Info.plist"
        if not info.is_file() or info.stat().st_size == 0:
            fail("MOBILE_RELEASE_012", "iOS 模拟器应用缺少非空的 Info.plist。")
        try:
            with info.open("rb") as source:
                metadata = plistlib.load(source)
        except (plistlib.InvalidFileException, ValueError, TypeError, ExpatError):
            fail("MOBILE_RELEASE_013", "iOS 模拟器应用的 Info.plist 无效。")
        executable = metadata.get("CFBundleExecutable") if isinstance(metadata, dict) else None
        if not isinstance(executable, str) or not executable or Path(executable).name != executable:
            fail("MOBILE_RELEASE_014", "iOS 模拟器应用未声明有效的可执行文件名。")
        binary = bundle / executable
        if not binary.is_file() or binary.stat().st_size == 0 or not os.access(binary, os.X_OK):
            fail("MOBILE_RELEASE_015", "iOS 模拟器应用的可执行文件缺失、为空或没有执行权限。")
        archive = directory / f"{bundle.stem}-ios-simulator.tar.gz"
        # tar 保存应用的可执行权限与符号链接，避免直接上传目录后无法安装。
        with tarfile.open(archive, "w:gz") as output:
            output.add(bundle, arcname=bundle.name)
        artifacts.append(archive)
        print("已归档 iOS 模拟器应用并保留可执行权限。")
    sums = root / "SHA256SUMS"
    # 移动制品保留上传时的子目录，因此校验路径从发布根目录开始。
    # 仅替换本次移动条目，保留桌面构建原有的校验清单契约。
    names = {path.name for path in artifacts}
    lines = sums.read_text(encoding="utf-8").splitlines() if sums.is_file() else []
    lines = [line for line in lines if Path(line.split("  ", 1)[-1]).name not in names]
    for path in artifacts:
        digest = hashlib.sha256()
        with path.open("rb") as source:
            for block in iter(lambda: source.read(1024 * 1024), b""):
                digest.update(block)
        lines.append(f"{digest.hexdigest()}  {path.relative_to(root).as_posix()}")
    sums.write_text("\n".join(lines) + "\n", encoding="utf-8")
    print(f"已校验 {len(artifacts)} 个移动制品。")


def main():
    """接收正式发布脚本传入的阶段、目录和平台白名单。"""
    if len(sys.argv) != 4 or sys.argv[1] not in {"configure", "finalize"}:
        fail("MOBILE_RELEASE_011", "用法：mobile-release.py configure|finalize 目录 平台列表")
    targets = sys.argv[3].split(",")
    if not any(t in {"android", "ios", "ios/arm64", "ios/simulator"} or t.startswith("android/") for t in targets):
        return
    root = Path(sys.argv[2])
    if sys.argv[1] == "configure":
        configure(root, targets)
    else:
        finalize(root, targets)


if __name__ == "__main__":
    main()
