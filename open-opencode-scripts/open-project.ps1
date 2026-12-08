# 在项目目录（当前工作目录）先拉取远端最新代码，再启动 OpenCode。
# 由 open-opencode-all.cmd 的各个页签调用；opencode 用 --continue 进入该项目最新的 session。
#
# 拉取失败（本地改动冲突、分支分叉、无远端）时只提示，不阻塞 OpenCode 启动：
# 页签仍然可用，用户自己处理后重跑即可。

git pull --ff-only
if ($LASTEXITCODE -ne 0) {
    Write-Host "[open-opencode] git pull 失败（退出码 $LASTEXITCODE），继续在本地代码上启动 OpenCode" -ForegroundColor Yellow
}

opencode --continue
