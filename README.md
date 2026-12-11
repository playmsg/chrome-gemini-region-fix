# Chrome Gemini 地区缓存修复工具（Windows）

这个工具针对 Chrome 侧栏显示“无法使用 Chrome 中的 Gemini”，并提示“Chrome 中的 Gemini 正在向更多地区开放，但尚未覆盖所有地区”的问题。尤其适用于 Gemini 网页版仍可访问、只有 Chrome 侧栏无法使用的情况。工具会备份并修改 Chrome 本机保存的地区元数据，但不保证能改变 Google 服务器端资格。

![Chrome 侧栏提示 Gemini 尚未覆盖所在地区](assets/chrome-gemini-region-unavailable.png)

## 普通用户

下载并双击 `GeminiRegionFix.exe`，打开 Windows 桌面窗口。窗口里可以查看或选择 Chrome 用户数据目录，并执行：

- **预览**：读取并列出将要修改的本地字段，不写入文件。
- **确认应用**：再次检查文件；明确确认后创建备份并写入。
- **恢复最近备份**：显示备份位置并确认后恢复。

每项读写操作都会检查 Chrome 是否已退出。程序不会强制结束 Chrome。程序不需要安装 Python、Go 或其他运行时。默认目录为 `%LOCALAPPDATA%\Google\Chrome\User Data`。
预览、备份和恢复在后台执行，窗口会显示当前状态。

## 命令行

也可以在 PowerShell 中运行。默认仅预览：

```powershell
.\GeminiRegionFix.exe --preview
```

确认预览后应用：

```powershell
.\GeminiRegionFix.exe --apply
```

自定义 Chrome 用户数据目录：

```powershell
.\GeminiRegionFix.exe --user-data-dir "D:\Chrome\User Data" --preview
```

恢复指定备份：

```powershell
.\GeminiRegionFix.exe --user-data-dir "D:\Chrome\User Data" --restore "C:\Users\你的用户名\AppData\Local\Google\Chrome\CodexBackups\Gemini-region-时间戳"
```

## 从源码构建

安装 Go 后，在项目目录执行：

```powershell
go build -trimpath -ldflags="-s -w -H windowsgui" -o GeminiRegionFix.exe .
```

项目包含 Windows 通用控件清单及 amd64 资源文件。生成的 EXE 包含所需依赖，可单独分发和运行。

## 处理内容

工具处理 Chrome `User Data` 根目录下的：

- `Local State` 中的 `variations_country`、`variations_permanent_consistency_country` 和现有 `is_glic_eligible` 字段
- `VariationsSeedV2`、`VariationsSafeSeedV2` 中现有的 session/permanent country 字段

seed 文件是 Zstandard 压缩的 protobuf。工具只替换已有的地区字段，保留其余 protobuf 字段；备份在 `%LOCALAPPDATA%\Google\Chrome\CodexBackups\`，并带 SHA-256 校验清单。

## 限制

- 需要先退出所有 Chrome 窗口；程序不会强制结束 Chrome。
- 只修改本机缓存，不会改变 IP 出口、Google 账号国家/地区或 Google 服务器端资格。Chrome 或 Google 之后可能重新下载 seed 并覆盖缓存值。
- [Google 官方说明](https://support.google.com/chrome/answer/17140089?hl=zh-Hans)：Chrome 中的 Gemini 受地区、语言、年龄和逐步开放等条件限制；此工具不能替代这些条件。
- 修改本地配置可能违反适用的服务条款或地区要求。请自行确认你有权修改并使用该功能。
- 本项目与 Google 无关，也不保证适用于所有 Chrome 版本、账号或网络环境。

## License

MIT，详见 [LICENSE](LICENSE)。
