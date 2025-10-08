# Storage-Optimizer-Image  (存储优化器-图片)

这是一个使用 Go 语言编写的高效并发图片压缩工具，将指定目录下的 `jpg(jpeg)` 和 `png` 图片批量转换为 `webp` 格式。它能根据源图片的特性（有损或无损），自动选择最合适的 WebP 压缩方式，以在保持高质量的同时，显著减小文件体积。

在通常情况下，该工具可以帮助你节省 **30% ~ 60%** 的图片存储空间。

## ✨ 主要特性

*   **智能压缩**: 自动为 PNG 图片选择无损 WebP 压缩，为 JPG/JPEG 图片选择有损 WebP 压缩。
*   **高性能并发**: 利用 Go 语言的并发特性，同时处理多个转换任务，最大化利用 CPU 资源。
*   **原地替换**: 成功转换后，会自动删除源文件，使用生成的 WebP 文件替代。
*   **高度可配置**: 支持并发转换、自定义WebP 压缩质量、单文件处理超时和失败重试次数。

## ⚙️ 先决条件

在运行此工具之前，你必须在你的系统上安装 **ffmpeg**，并且确保其支持 `libwebp` 编码器。

1.  **安装 ffmpeg**:
    *   **Windows**: 可以从 [ffmpeg 官网](https://ffmpeg.org/download.html) 下载预编译好的可执行文件。
    *   **macOS**: 可以使用 [Homebrew](https://brew.sh/) 安装: `brew install ffmpeg`
    *   **Linux**: 使用你的发行版包管理器安装，例如在 Ubuntu/Debian 上: `sudo apt update && sudo apt install ffmpeg`

2.  **验证 `libwebp` 支持**:
    打开你的终端或命令提示符，运行以下命令：
    ```bash
    ffmpeg -encoders | grep libwebp
    ```
    如果你看到包含 `libwebp` 的输出行，说明你的 ffmpeg 版本支持 WebP 编码。

## 🚀 使用方法
在可执行文件处打开终端，然后执行以下命令(以Windows Powershell示例)：
```shell
.\storage-optimizer.exe
```
程序将会开始扫描可执行文件同级的 `src` 目录并转换所有支持的图片。

### 命令行参数

你可以通过命令行参数来调整工具的行为：

*   `-src`: 源图片目录。
    *   **默认值**: `./src`
    *   **示例**: `go run main.go -src /path/to/your/images`

*   `-c`: 并发转换任务的数量。建议设置为小于或等于你的 CPU 核心数。
    *   **默认值**: 系统 CPU 核心数 (`runtime.NumCPU()`)
    *   **示例**: `go run main.go -c 4`

*   `-q`: WebP 的质量参数 (仅对 JPG/JPEG 生效)。数值范围 0-100，数值越高，质量越好，文件体积也越大。
    *   **默认值**: `95`
    *   **示例**: `go run main.go -q 80`

*   `-timeout`: 单个文件转换的超时时间。
    *   **默认值**: `30m` (30分钟)
    *   **示例**: `go run main.go -timeout 5m`

*   `-retries`: 单个文件转换失败后的重试次数。
    *   **默认值**: `1`
    *   **示例**: `go run main.go -retries 3`

### 组合示例

转换位于 `D:\data\images` 目录下的所有图片，使用 8 个CPU核心，JPEG 压缩质量为 90，并且每个文件最多重试 2 次：
```bash
go run main.go -src D:\data\images -c 8 -q 90 -retries 2
```

## 🛠️ 工作原理

1.  **初始化与检查**: 程序启动时会解析命令行参数，并检查 `ffmpeg` 是否存在于指定路径且支持 `libwebp`。
2.  **任务分发**: 程序会遍历指定的源目录 (`-src`)，查找所有 `.jpg`, `.jpeg`, 和 `.png` 文件。
3.  **并发处理**: 查找到的每个图片文件都会被封装成一个转换任务（Job），并发送到一个任务通道中。一个由多个 Go 协程（goroutine）组成的 Worker 池会从通道中接收任务并并发执行。
4.  **智能转换**:
    *   如果源文件是 `.png`，程序会调用 ffmpeg 使用 `-lossless 1` 参数进行无损压缩。
    *   如果源文件是 `.jpg` 或 `.jpeg`，则使用 `-quality` 参数进行有损压缩。
5.  **安全写入**:
    *   转换时，会先生成一个 `.tmp.webp` 临时文件。
    *   转换成功后，通过原子性的 `os.Rename` 操作将其重命名为最终的 `.webp` 文件。
    *   这个过程确保了即使在转换中途程序被中断，也不会留下损坏的目标文件。
6.  **替换源文件**: 临时文件被成功重命名后，原始的图片文件将被删除，从而完成“原地替换”。
7.  **日志记录**: 所有的操作，包括开始、成功、失败、重试和跳过，都会被记录到控制台，方便追踪进度和排查问题。

## 🤝 贡献

欢迎通过提交 Pull Requests 或 Issues 来为这个项目做出贡献，接下来还会有针对视频、音频的存储优化器。