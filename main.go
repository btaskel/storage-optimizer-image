package main

import (
	"context"
	"flag"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const defaultFfmpeg = "D:\\Project\\Go Project\\convert\\awesomeProject1\\av1\\bin\\ffmpeg.exe"

type Job struct {
	Src string
	Dst string
	Tmp string
}

var (
	srcDir            string
	concurrency       int
	quality           int
	timeoutPerFile    time.Duration
	retries           int
	logging           bool
	batchSize         int
	ffmpegPath        string
	threadsPerProcess int
)

func init() {
	flag.StringVar(&srcDir, "src", "D:\\H盘主分区\\图集", "源图像目录")
	flag.IntVar(&concurrency, "c", 1, "并发 ffmpeg 进程数（worker 数）")
	flag.IntVar(&batchSize, "batch", runtime.NumCPU()*2, "每个 ffmpeg 进程一次处理的文件数量（批大小）")
	flag.IntVar(&quality, "q", 95, "WebP 质量参数 (0-100)")
	flag.DurationVar(&timeoutPerFile, "timeout", 30*time.Minute, "单文件超时时间（用于估算批次超时）")
	flag.IntVar(&retries, "retries", 1, "失败重试次数")
	flag.BoolVar(&logging, "logging", false, "是否为 ffmpeg 输出记录日志文件")
	flag.StringVar(&ffmpegPath, "ffmpeg", defaultFfmpeg, "ffmpeg 可执行路径（默认使用 PATH 中 ffmpeg）")
	flag.IntVar(&threadsPerProcess, "threads-per-proc", runtime.NumCPU(), "每个 ffmpeg 进程使用的线程数（0 表示自动计算 CPU/concurrency）")
}

func main() {
	flag.Parse()

	if concurrency < 1 {
		concurrency = 1
	}
	if batchSize < 1 {
		batchSize = 1
	}
	if ffmpegPath == "" {
		ffmpegPath = defaultFfmpeg
	}

	// 自动计算 threadsPerProcess（若用户未指定）
	if threadsPerProcess <= 0 {
		threadsPerProcess = runtime.NumCPU() / concurrency
		if threadsPerProcess < 1 {
			threadsPerProcess = 1
		}
	}

	log.Printf("ffmpeg path: %s", ffmpegPath)
	log.Printf("src: %s, concurrency: %d, batch: %d, quality: %d, threads/proc: %d",
		srcDir, concurrency, batchSize, quality, threadsPerProcess)

	// 校验 ffmpeg 与 libwebp 支持（粗略）
	if _, err := exec.LookPath(ffmpegPath); err != nil {
		if _, err2 := os.Stat(ffmpegPath); err2 != nil {
			log.Fatalf("ffmpeg 未找到: %v", err)
		}
	}

	out, err := exec.Command(ffmpegPath, "-hide_banner", "-encoders").CombinedOutput()
	if err != nil {
		log.Fatalf("运行 ffmpeg -encoders 失败: %v\noutput:%s", err, string(out))
	}
	if !strings.Contains(string(out), "libwebp") {
		log.Fatalf("ffmpeg 未编译 libwebp 支持（ffmpeg -encoders 输出中未找到 libwebp）")
	}

	// 收集所有任务到 slice（为批处理方便）
	extensions := map[string]bool{".jpg": true, ".jpeg": true, ".png": true}
	var allJobs []Job
	err = filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			log.Printf("访问 %s 失败: %v", path, err)
			return nil
		}
		if d.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		if !extensions[ext] {
			return nil
		}
		abs, aerr := filepath.Abs(path)
		if aerr != nil {
			log.Printf("无法获取绝对路径 (%s): %v — 跳过", path, aerr)
			return nil
		}
		dir := filepath.Dir(abs)
		base := filepath.Base(abs)
		baseNoExt := strings.TrimSuffix(base, ext)
		dst := filepath.Join(dir, baseNoExt+".webp")
		ext2 := filepath.Ext(dst) // ".webp"
		baseNoExtDst := strings.TrimSuffix(dst, ext2)
		tmp := baseNoExtDst + ".tmp" + ext2 // e.g. "file.webp" -> "file.tmp.webp"

		// 先检查并删除可能的未完成临时文件（如果存在）
		if _, terr := os.Stat(tmp); terr == nil {
			if remErr := os.Remove(tmp); remErr != nil {
				log.Printf("警告: 无法删除未完成的临时文件 %s: %v", tmp, remErr)
			} else {
				log.Printf("已删除未完成的临时文件: %s", tmp)
			}
		}

		// 若目标已存在且非 0 字节则跳过
		if fi, e := os.Stat(dst); e == nil && fi.Size() > 0 {
			log.Printf("目标已存在，跳过: %s", dst)
			return nil
		}

		// 检查图片尺寸
		f, ferr := os.Open(abs)
		if ferr != nil {
			log.Printf("无法打开文件 %s: %v — 跳过", abs, ferr)
			return nil
		}
		defer f.Close()
		config, _, cerr := image.DecodeConfig(f)
		if cerr != nil {
			log.Printf("无法解码图片配置 %s: %v — 跳过", abs, cerr)
			return nil
		}
		if config.Width > 16383 || config.Height > 16383 {
			log.Printf("图片尺寸超过16383 (%dx%d)，跳过: %s", config.Width, config.Height, abs)
			return nil
		}

		allJobs = append(allJobs, Job{Src: abs, Dst: dst, Tmp: tmp})
		return nil
	})
	if err != nil {
		log.Fatalf("遍历源目录错误: %v", err)
	}
	if len(allJobs) == 0 {
		log.Println("没有发现需要转换的文件，退出。")
		return
	}
	log.Printf("发现 %d 个待处理文件", len(allJobs))

	// 把 jobs 分割成 batch 列表
	var batches [][]Job
	for i := 0; i < len(allJobs); i += batchSize {
		end := i + batchSize
		if end > len(allJobs) {
			end = len(allJobs)
		}
		batches = append(batches, allJobs[i:end])
	}

	// 并发执行 batches（每个 batch 用一条 ffmpeg 命令）
	var wg sync.WaitGroup
	batchCh := make(chan []Job, len(batches))
	for _, b := range batches {
		batchCh <- b
	}
	close(batchCh)

	sem := make(chan struct{}, concurrency)
	var mu sync.Mutex
	var failed int
	var completed int
	total := len(allJobs)

	for b := range batchCh {
		wg.Add(1)
		sem <- struct{}{}
		go func(batchJobs []Job) {
			defer wg.Done()
			defer func() { <-sem }()
			// 重试机制
			for attempt := 0; attempt <= retries; attempt++ {
				if err = processBatch(batchJobs); err != nil {
					log.Printf("批次处理失败（重试 %d/%d）: %v", attempt+1, retries, err)
					if attempt == retries {
						mu.Lock()
						failed += len(batchJobs)
						mu.Unlock()
					} else {
						time.Sleep(5 * time.Second)
						continue
					}
				} else {
					mu.Lock()
					completed += len(batchJobs)
					log.Printf("进度: %d/%d (%.2f%%)", completed, total, float64(completed)/float64(total)*100)
					mu.Unlock()
				}
				// 成功则跳出重试循环
				break
			}
		}(b)
	}
	wg.Wait()

	if failed > 0 {
		log.Printf("完成，但有 %d 个文件失败（见日志）。", failed)
	} else {
		log.Println("全部任务完成")
	}
}

// processBatch: 使用单次 ffmpeg 调用处理多个文件
func processBatch(batch []Job) error {
	// 先检查源文件都存在，计算合理的 timeout（按文件数估算）
	for _, j := range batch {
		if _, err := os.Stat(j.Src); os.IsNotExist(err) {
			return fmt.Errorf("源文件不存在: %s", j.Src)
		}
	}

	// 构造 ffmpeg 参数
	args := []string{"-hide_banner", "-y"}
	// 线程数
	args = append(args, "-threads", strconv.Itoa(threadsPerProcess))

	// 将每个输入追加
	for _, j := range batch {
		args = append(args, "-i", j.Src)
	}

	// 对每个输入，添加 -map 和对应的输出选项（注意：ffmpeg 的选项会作用于紧接着的输出）
	for idx, j := range batch {
		// map 输入的视频流（索引 idx）
		args = append(args, "-map", fmt.Sprintf("%d:v", idx))
		// 对于每个输出，先添加编码器与参数（这些参数应用到紧随其后的输出）
		srcExt := strings.ToLower(filepath.Ext(j.Src))
		// 使用 libwebp
		args = append(args, "-c:v", "libwebp")
		// per-output options
		if srcExt == ".png" {
			args = append(args, "-lossless", "1", "-compression_level", "10")
		} else {
			args = append(args, "-quality", fmt.Sprintf("%d", quality), "-compression_level", "10")
		}
		// 输出为临时文件路径（ffmpeg 会覆盖）
		args = append(args, j.Tmp)
	}

	// 估算超时：以单个文件超时为基准 * 批大小的一个因子（以避免无限等待）
	totalTimeout := timeoutPerFile * time.Duration(len(batch))
	// 限制最大超时为 4 * timeoutPerFile（避免过于巨大）
	maxTimeout := timeoutPerFile * 4
	if totalTimeout > maxTimeout {
		totalTimeout = maxTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), totalTimeout)
	defer cancel()

	// 创建日志文件（可选）
	var logFile *os.File
	if logging {
		// batch 第一个文件名作索引
		prefix := filepath.Base(batch[0].Dst)
		logPath := filepath.Join(os.TempDir(), fmt.Sprintf("ffmpeg_batch_%s.log", prefix))
		lf, err := os.Create(logPath)
		if err == nil {
			logFile = lf
			defer lf.Close()
			log.Printf("batch 日志写入: %s", logPath)
		} else {
			log.Printf("无法创建 batch 日志文件: %v", err)
		}
	}

	cmd := exec.CommandContext(ctx, ffmpegPath, args...)
	if logFile != nil {
		cmd.Stdout = logFile
		cmd.Stderr = logFile
	} else {
		// 若不记录日志，把输出丢弃以免占用内存
		cmd.Stdout = nil
		cmd.Stderr = nil
	}

	start := time.Now()
	if err := cmd.Run(); err != nil {
		// 若失败，清理可能生成的 tmp 文件（尽量），保留源文件
		for _, j := range batch {
			_ = os.Remove(j.Tmp)
		}
		return fmt.Errorf("ffmpeg 批次执行失败: %v", err)
	}

	// 检查并把 tmp 重命名为目标（原子替换）
	for _, j := range batch {
		// 确保 tmp 存在且非 0
		fi, err := os.Stat(j.Tmp)
		if err != nil {
			// 若某个文件没有生成，视为批次失败（也可仅记录警告）
			// 尝试清理其余 tmp，保留源文件
			for _, jj := range batch {
				_ = os.Remove(jj.Tmp)
			}
			return fmt.Errorf("输出临时文件不存在: %s", j.Tmp)
		}
		if fi.Size() == 0 {
			for _, jj := range batch {
				_ = os.Remove(jj.Tmp)
			}
			return fmt.Errorf("输出临时文件大小为 0: %s", j.Tmp)
		}
		// 原子重命名
		if err = os.Rename(j.Tmp, j.Dst); err != nil {
			// 若重命名失败，清理 tmp 并返回错误，保留源文件
			for _, jj := range batch {
				_ = os.Remove(jj.Tmp)
			}
			return fmt.Errorf("重命名失败: %v", err)
		}
		// 只有成功后，才删除源文件（如果与目标不相同）
		if j.Src != j.Dst {
			if err := os.Remove(j.Src); err != nil {
				log.Printf("警告: 无法删除原文件 %s: %v", j.Src, err)
			} else {
				log.Printf("已删除原文件: %s", j.Src)
			}
		}
	}

	elapsed := time.Since(start)
	log.Printf("批次完成: %d files, 耗时 %s", len(batch), elapsed.String())
	return nil
}
