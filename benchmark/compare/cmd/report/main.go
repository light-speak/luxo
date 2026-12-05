package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"luxo-benchmark/internal/report"
)

func main() {
	queries := flag.Bool("queries", false, "validate database query comparison and output JSON")
	assets := flag.String("query-assets", "", "path to a relocated query fixture bundle")
	input := flag.String("input", "", "comparison evidence directory")
	flag.Parse()
	if *queries {
		summary, err := report.ReadQueriesWithAssets(*input, *assets)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := json.NewEncoder(os.Stdout).Encode(summary); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if !summary.Complete {
			os.Exit(1)
		}
		return
	}
	summary, err := report.Read(*input)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if !summary.Complete {
		fmt.Println("数据不完整或未通过检查，不生成对比表：")
		for _, issue := range summary.Issues {
			fmt.Println("-", issue)
		}
		os.Exit(1)
	}
	fmt.Printf("本机固定资源观测（不等于性能门禁通过）：%d bytes，%d 并发，每框架 %d 轮。\n\n", summary.Config.Size, summary.Config.Concurrency, summary.Config.Rounds)
	fmt.Println("| 框架 | 请求/秒 最小 / 中位 / 最大 | 各轮 P50 中位 μs | 各轮 P95 中位 μs | 各轮 P99 中位 μs |")
	fmt.Println("| --- | --- | --- | --- | --- |")
	for _, row := range summary.Rows {
		fmt.Printf("| %s | %.0f / %.0f / %.0f | %.1f | %.1f | %.1f |\n", row.Framework, row.RPS.Min, row.RPS.Median, row.RPS.Max, row.P50Ns.Median/1000, row.P95Ns.Median/1000, row.P99Ns.Median/1000)
	}
	fmt.Println("\n分位数为各轮分位数的中位数，不是合并请求后的全局分位数。主机CPU空闲率仅记录，不作80%否决；需审阅全部轮次分布及资源采样，持续干扰或顺序漂移时不得据此判定性能优劣。通过完整性检查不代表环境独占或性能获批。")
}
