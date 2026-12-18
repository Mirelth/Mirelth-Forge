package tools

// LargeRepoExplorationGuidance is shown to the main agent alongside the
// spawn_agent tool. It pins down when delegating read-only exploration of a
// large repository pays off, and the concise report contract explorers follow.
const LargeRepoExplorationGuidance = `大仓只读探索触发准则（spawn_agent + explorer 只读工具集）：
- 建议触发：仓库规模大（数千文件、多语言/多模块或缺少 LSP 符号导航）；目标入口未知、需要跨 ≥3 个目录追踪调用链；预计需要 ≥4 轮 read_file/batch_read/grep/glob/repo_map 才能定位；存在多个互不依赖的调研子问题。
- 不要触发：已知单文件路径的直接读取或修改；小仓库单次 grep/glob 即可回答；需要写文件的任务（改用 coder/tester）。
- 调用规范：role="explorer" 使用 ReadOnlyTools（read_file/batch_read/list_dir/glob/grep/repo_map/diagnostics/lsp_*），单次并行 1-3 个 explorer；每个任务写清子目标、限定目录或文件范围与期望输出。
- 摘要契约：explorer 最终只返回精简摘要（≤15 行、约 200 词），依次包含结论、关键文件:行号与符号（≤10 条）、关键代码片段或调用链（≤5 行）、未确认项/风险、建议下一步；不得粘贴整文件或编造路径行号。`

// SubagentConciseSummaryContract is prepended to subagent system prompts so
// every role reports facts first, cites exact locations, and stays concise.
const SubagentConciseSummaryContract = `子代理输出规范：结论先行、事实准确；引用精确的相对路径与行号/符号名，不粘贴整文件、不复述原始任务；未找到目标时直说已检索的范围与关键词，不得编造文件或行号。`

// ExplorerSummaryContract is appended to read-only explorer task prompts. It
// turns the report into a compact, predictable structure the main agent can
// merge across parallel explorers without flooding its context window.
const ExplorerSummaryContract = `只读探索子代理精简摘要规范：
- 只做只读检索，不修改文件；优先 repo_map → grep/glob → 定向 read_file，已定位多个候选文件或片段时用一轮 batch_read 批量读取，避免整文件倾倒。
- 最终答复控制在一屏内（≤15 行、约 200 词），按以下结构输出：
  1. 结论/直接答案（1-3 句）
  2. 关键位置：精确的 相对路径:行号 与符号名（最多 10 条）
  3. 关键证据：≤5 行代码片段或调用链
  4. 未确认项/风险（没有则写“无”）
  5. 建议下一步（无需后续则写“无”）
- 未找到目标时，直接说明已检索范围与关键词，不得编造文件或行号。`
