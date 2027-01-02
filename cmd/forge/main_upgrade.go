package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/upgrade"
	forgeversion "github.com/Mirelth/Mirelth-Forge/internal/version"
)

// runUpgrade implements `forge upgrade [--check] [--yes]`.
func runUpgrade(ctx context.Context, apply, checkOnly bool) int {
	current := forgeversion.Get()
	client := &http.Client{
		Timeout: 45 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if !upgrade.HostAllowed(req.URL.Hostname()) {
				return fmt.Errorf("拒绝重定向到非 GitHub 主机：%s", req.URL.Hostname())
			}
			if len(via) >= 5 {
				return errors.New("重定向次数过多")
			}
			return nil
		},
	}
	fmt.Printf("当前版本：%s\n", current)
	rel, newer, err := upgrade.Check(ctx, client, upgrade.DefaultAPIURL, current)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	fmt.Printf("最新版本：%s\n", rel.Version)
	if !newer {
		fmt.Println("已是最新版本。")
		return 0
	}
	if checkOnly {
		fmt.Println("发现新版本。运行 `forge upgrade --yes` 安装。")
		return 0
	}
	if !apply {
		fmt.Println("发现新版本。为避免意外替换，安装需要显式传入 --yes。")
		return 0
	}

	asset := upgrade.AssetName(rel.Version, goruntime.GOOS, goruntime.GOARCH)
	assetURL, ok := rel.Assets[asset]
	if !ok {
		fmt.Fprintf(os.Stderr, "该版本没有提供 %s 的构建产物（%s）。\n", goruntime.GOOS+"/"+goruntime.GOARCH, asset)
		return 1
	}
	sumsURL, ok := rel.Assets[upgrade.ChecksumAssetName()]
	if !ok {
		fmt.Fprintln(os.Stderr, "该版本缺少 SHA256SUMS.txt，已拒绝自动更新。")
		return 1
	}
	sigURL, ok := rel.Assets[upgrade.SignatureAssetName()]
	if !ok {
		fmt.Fprintln(os.Stderr, "该版本缺少 SHA256SUMS.txt.sig 签名，已拒绝自动更新。")
		return 1
	}
	fmt.Printf("下载校验和与 %s …\n", asset)
	sumsRaw, err := upgrade.Download(ctx, client, sumsURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	sigRaw, err := upgrade.Download(ctx, client, sigURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	pub, err := upgrade.ReleasePublicKey()
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	if err := upgrade.VerifyChecksumSignature(sumsRaw, sigRaw, pub); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	sums, err := upgrade.ParseChecksums(sumsRaw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	want, ok := sums[asset]
	if !ok {
		fmt.Fprintf(os.Stderr, "校验和文件中没有 %s，已拒绝更新。\n", asset)
		return 1
	}

	archive, err := upgrade.Download(ctx, client, assetURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	if err := upgrade.VerifyChecksum(archive, want); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	bin, err := upgrade.ExtractBinary(asset, archive)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}

	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "定位当前可执行文件失败：%v\n", err)
		return 1
	}
	if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil {
		exe = resolved
	}
	if err := upgrade.Install(exe, bin); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	fmt.Printf("✓ 已更新到 %s：%s\n", rel.Version, exe)
	if goruntime.GOOS == "windows" {
		fmt.Println("请重新打开终端后再运行 forge；旧的 forge.exe.old 会在下次更新时清理。")
	}
	return 0
}
