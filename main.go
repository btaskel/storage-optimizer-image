package main

import (
	"context"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// 请根据实际把路径替换为你的 ffmpeg 可执行路径（或保持 "ffmpeg" 以使用 PATH 中的版本）
const ffmpegPath = "ffmpeg"

// Job 表示一个转换任务
type Job struct {
	Src string
	Dst string
}

// 配置项
var (
	srcDir         string
	concurrency    int
	quality        int
	timeoutPerFile time.Duration
	retries        int
	logging        bool
)

func init() {
	flag.StringVar(&srcDir, "src", "./src", "源图像目录")
	flag.IntVar(&concurrency, "c", runtime.NumCPU(), "并发转换数量（建议小于 CPU 数）")
	flag.IntVar(&quality, "q", 95, "WebP 质量参数 (0-100, 较高=更好质量)")
	flag.DurationVar(&timeoutPerFile, "timeout", 30*time.Minute, "单文件超时时间")
	flag.IntVar(&retries, "retries", 1, "失败重试次数")
	flag.BoolVar(&logging, "logging", false, "是否记录转换日志")
}

func main() {
	flag.Parse()

	log.Printf("ffmpeg path: %s\n", ffmpegPath)
	log.Printf("src: %s\n concurrency: %d\n quality: %d\n",
		srcDir, concurrency, quality)

	// 检查 ffmpeg 可执行
	if _, err := os.Stat(ffmpegPath); err != nil {
		if _, err2 := exec.LookPath(ffmpegPath); err2 != nil {
			log.Fatalf("ffmpeg not found at %s: %v", ffmpegPath, err)
		}
	}

	// 检查 ffmpeg 是否支持 libwebp（粗略检查）
	out, err := exec.Command(ffmpegPath, "-hide_banner", "-encoders").CombinedOutput()
	if err != nil {
		log.Fatalf("failed to run ffmpeg -encoders: %v\noutput:%s", err, string(out))
	}
	if !strings.Contains(string(out), "libwebp") {
		log.Fatalf("ffmpeg was not built with libwebp support (no 'libwebp' in ffmpeg -encoders output).")
	}

	// 收集任务
	jobs := make(chan Job, 256)
	var wg sync.WaitGroup

	// 启动 worker 池
	if concurrency < 1 {
		concurrency = 1
	}
	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for job := range jobs {
				for attempt := 0; attempt <= retries; attempt++ {
					errLocal := processOne(job)
					if errLocal == nil {
						break
					}
					log.Printf("[worker %d] 转换失败（重试 %d/%d）: %v\n", id, attempt+1, retries, errLocal)
					if attempt == retries {
						log.Printf("[worker %d] 最终失败: %s -> %s\n", id, job.Src, job.Dst)
					} else {
						time.Sleep(5 * time.Second)
					}
				}
			}
		}(i)
	}

	// 遍历 srcDir，添加图像文件到 jobs
	extensions := map[string]bool{".jpg": true, ".jpeg": true, ".png": true}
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

		// 将源路径转为绝对路径，减少相对路径导致的问题
		absSrc, aerr := filepath.Abs(path)
		if aerr != nil {
			log.Printf("无法获取绝对路径 (%s): %v — 将跳过", path, aerr)
			return nil
		}

		// 计算目标路径：在原目录下，替换扩展名为 .webp
		dir := filepath.Dir(absSrc)
		base := filepath.Base(absSrc)
		baseNoExt := strings.TrimSuffix(base, ext)
		dstPath := filepath.Join(dir, baseNoExt+".webp")

		// 若已存在并非 0 字节则跳过（可扩展为更严格校验）
		if fi, e := os.Stat(dstPath); e == nil && fi.Size() > 0 {
			log.Printf("目标已存在，跳过: %s", dstPath)
			return nil
		}
		jobs <- Job{Src: absSrc, Dst: dstPath}
		return nil
	})
	if err != nil {
		log.Printf("遍历源目录错误: %v", err)
	}

	close(jobs)
	wg.Wait()
	log.Println("全部任务完成")
}

// processOne: 单文件处理（临时文件、写日志、超时、原子重命名，并替换原文件）
func processOne(job Job) error {
	log.Printf("开始: %s -> %s", job.Src, job.Dst)

	// 确认源文件存在（使用绝对路径）
	if absSrc, err := filepath.Abs(job.Src); err != nil {
		return fmt.Errorf("无法获取源文件绝对路径: %v", err)
	} else {
		if _, statErr := os.Stat(absSrc); os.IsNotExist(statErr) {
			return fmt.Errorf("源文件不存在: %s", absSrc)
		}
		// 覆盖为绝对路径，确保 ffmpeg 能正确访问
		job.Src = absSrc
	}

	// 构造临时文件路径：在原始扩展前插入 ".tmp"，保证临时文件仍以容器扩展名结尾
	ext := filepath.Ext(job.Dst)
	baseNoExt := strings.TrimSuffix(job.Dst, ext)
	tmp := baseNoExt + ".tmp" + ext

	// 如果目标已存在且非 0 字节则直接跳过
	if fi, err := os.Stat(job.Dst); err == nil && fi.Size() > 0 {
		log.Printf("目标已存在，跳过: %s", job.Dst)
		return nil
	}

	// 确保临时目录存在
	if err := os.MkdirAll(filepath.Dir(tmp), 0o755); err != nil {
		return fmt.Errorf("创建临时目录失败: %v", err)
	}

	// 根据源文件扩展名决定参数
	srcExt := strings.ToLower(filepath.Ext(job.Src))
	var args []string
	if srcExt == ".png" {
		args = []string{
			"-y",
			"-i", job.Src,
			"-c:v", "libwebp",
			"-lossless", "1",
			"-compression_level", "6",
			tmp,
		}
	} else { // .jpg 或 .jpeg
		args = []string{
			"-y",
			"-i", job.Src,
			"-c:v", "libwebp",
			"-quality", fmt.Sprintf("%d", quality),
			"-compression_level", "6",
			tmp,
		}
	}

	// context 超时
	ctx, cancel := context.WithTimeout(context.Background(), timeoutPerFile)
	defer cancel()

	cmd := exec.CommandContext(ctx, ffmpegPath, args...)

	// 将 ffmpeg 的 stdout/stderr 写到 log 文件，避免 CombinedOutput 导致内存问题
	if logging {
		logf := tmp + ".log"
		lf, err := os.Create(logf)
		if err != nil {
			return fmt.Errorf("无法创建日志文件: %v", err)
		}
		defer lf.Close()
		cmd.Stdout = lf
		cmd.Stderr = lf
	}

	start := time.Now()
	if err := cmd.Run(); err != nil {
		_ = os.Remove(tmp)
		// 返回时包含日志路径，便于你查看具体错误
		return fmt.Errorf("ffmpeg 执行失败: %v", err)
	}
	// 原子重命名
	if err := os.Rename(tmp, job.Dst); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("重命名失败: %v", err)
	}

	// 如果源文件和目标文件不同，删除源文件（实现替换）
	if job.Src != job.Dst {
		if err := os.Remove(job.Src); err != nil {
			log.Printf("警告: 无法删除原文件 %s: %v", job.Src, err)
		} else {
			log.Printf("已删除原文件: %s", job.Src)
		}
	}

	elapsed := time.Since(start)
	log.Printf("完成: %s -> %s （耗时 %s）", job.Src, job.Dst, elapsed.String())
	return nil
}
