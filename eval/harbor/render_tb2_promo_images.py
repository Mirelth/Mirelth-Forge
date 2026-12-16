from __future__ import annotations

import base64
import html
import json
import subprocess
import tempfile
from pathlib import Path

from PIL import Image

CHROME_PATH = r"C:\Program Files\Google\Chrome\Application\chrome.exe"

BASE_CSS = """
* { box-sizing: border-box; margin: 0; padding: 0; }
body {
  font-family: "Microsoft YaHei", "Segoe UI", system-ui, -apple-system, sans-serif;
  background: #F8FAFC;
  color: #0F172A;
  -webkit-font-smoothing: antialiased;
}
.slide {
  width: 1280px;
  height: 720px;
  padding: 24px 32px;
  background: #F8FAFC;
  display: flex;
  flex-direction: column;
  justify-content: space-between;
  overflow: hidden;
}
.header {
  display: flex;
  justify-content: space-between;
  align-items: center;
  margin-bottom: 12px;
}
.title { font-size: 23px; font-weight: 700; color: #0F172A; letter-spacing: -0.3px; }
.subtitle { font-size: 12.5px; color: #475569; margin-top: 3px; }
.pill {
  background: #DCFCE7;
  color: #166534;
  border: 1px solid #86EFAC;
  padding: 6px 14px;
  border-radius: 999px;
  font-size: 12.5px;
  font-weight: 700;
  white-space: nowrap;
}
.pill-blue {
  background: #DBEAFE;
  color: #1E40AF;
  border: 1px solid #93C5FD;
}
.card {
  background: #FFFFFF;
  border: 1px solid #E2E8F0;
  border-radius: 12px;
  padding: 14px 16px;
}
.card-title {
  font-size: 14px;
  font-weight: 700;
  color: #0F172A;
  margin-bottom: 8px;
  display: flex;
  justify-content: space-between;
  align-items: center;
}
.footer {
  font-size: 10.5px;
  color: #64748B;
  display: flex;
  justify-content: space-between;
  margin-top: 8px;
}
table { width: 100%; border-collapse: collapse; }
th, td {
  text-align: left;
  padding: 4.5px 6px;
  border-bottom: 1px solid #F1F5F9;
  font-size: 11px;
  line-height: 1.3;
}
th {
  color: #64748B;
  font-weight: 700;
  font-size: 10px;
  text-transform: uppercase;
  background: #F8FAFC;
  border-bottom: 1px solid #E2E8F0;
}
.num { text-align: right; font-variant-numeric: tabular-nums; }
.mono { font-family: "Cascadia Code", "Consolas", monospace; font-size: 10.5px; }
.badge {
  display: inline-block;
  padding: 1.5px 6px;
  border-radius: 5px;
  font-size: 9.5px;
  font-weight: 700;
}
.badge-pass { background: #DCFCE7; color: #166534; }
.badge-fail { background: #FEE2E2; color: #991B1B; }
.badge-err  { background: #E2E8F0; color: #334155; }
"""


def _badge(status: str) -> str:
    if status == "PASS":
        return '<span class="badge badge-pass">PASS</span>'
    if status == "FAIL":
        return '<span class="badge badge-fail">FAIL</span>'
    return '<span class="badge badge-err">ERR</span>'


def _fmt_tok(n: int) -> str:
    if n >= 1_000_000:
        return f"{n / 1_000_000:.2f}M"
    if n >= 1_000:
        return f"{n / 1_000:.1f}k"
    return str(n)


def render_slide_01(summary: dict, chart_b64: str) -> str:
    return f"""<!DOCTYPE html><html><head><meta charset="utf-8"><style>
{BASE_CSS}
.chart-wrap {{
  flex: 1;
  background: #FFFFFF;
  border: 1px solid #E2E8F0;
  border-radius: 12px;
  padding: 10px;
  display: flex;
  align-items: center;
  justify-content: center;
  overflow: hidden;
  min-height: 0;
}}
.chart-wrap img {{
  max-width: 100%;
  max-height: 100%;
  object-fit: contain;
  border-radius: 6px;
}}
</style></head><body>
<div class="slide">
  <div class="header">
    <div>
      <div class="title">Forge v1.0.0 · Terminal-Bench 2.0 外部基准评测报告</div>
      <div class="subtitle">全量 89 题沙箱实测 · DeepSeek v4.1 Flash · Harbor 0.28.0 · 单次采样 Pass@1</div>
    </div>
    <div class="pill">官方口径 Pass@1：{summary['overall_pass_rate']:.1f}%（{summary['passed']}/{summary['tasks']}）</div>
  </div>
  <div class="chart-wrap">
    <img src="data:image/png;base64,{chart_b64}" alt="Benchmark Chart" />
  </div>
  <div class="footer">
    <span>Forge v1.0.0 (CGO=0 Linux amd64) · docs/eval-baselines/terminal-bench-2.0-v1.0.0.md</span>
    <span>Slide 1 / 4 · 总览与核心指标</span>
  </div>
</div>
</body></html>"""


def render_slide_02(data: dict) -> str:
    s = data["summary"]
    fb = s["failure_breakdown"]
    tasks = data["tasks"]
    top5 = sorted(tasks, key=lambda x: x["cost_usd"], reverse=True)[:5]

    m1 = s["by_model"]["openkodo/deepseek-v4.1-flash-1017"]
    m2 = s["by_model"]["openkodo/deepseek-v4.1-flash-1214"]

    top5_rows = "".join(
        f"<tr><td class='mono'>{html.escape(t['task'])}</td><td>{_badge(t['status'])}</td>"
        f"<td class='num'>{_fmt_tok(t['input_tokens'])}/{_fmt_tok(t['output_tokens'])}</td>"
        f"<td class='num'>${t['cost_usd']:.2f}</td></tr>"
        for t in top5
    )

    fail_max = len(fb["fail_max_turns_exceeded"])
    pass_max = len(fb["pass_with_max_turns_exceeded"])
    fail_clean = len(fb["fail_verifier_after_normal_exit"])
    fail_err = len(fb["fail_agent_timeout_or_error"])
    err_unscored = len(fb["unscored_timeout_errors"])

    return f"""<!DOCTYPE html><html><head><meta charset="utf-8"><style>
{BASE_CSS}
.grid2 {{
  flex: 1;
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 14px;
  min-height: 0;
}}
.col {{ display: flex; flex-direction: column; gap: 12px; min-height: 0; }}
.kpi-mini {{
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  gap: 8px;
  margin-bottom: 4px;
}}
.mini-box {{
  background: #F8FAFC;
  border: 1px solid #E2E8F0;
  border-radius: 8px;
  padding: 8px 10px;
}}
.mini-lbl {{ font-size: 9.5px; color: #64748B; font-weight: 700; }}
.mini-val {{ font-size: 16px; font-weight: 700; color: #0F172A; margin-top: 2px; }}
.bullets {{ list-style: none; display: flex; flex-direction: column; gap: 6px; }}
.bullets li {{ font-size: 11px; line-height: 1.45; color: #1E293B; }}
.bullets strong {{ color: #0F172A; }}
</style></head><body>
<div class="slide">
  <div class="header">
    <div>
      <div class="title">评测配置、汇总统计与失败归因分析</div>
      <div class="subtitle">环境参数 · 分模型拆解 · 失败结构 · 高成本 Top-5 · 后续优化方向</div>
    </div>
    <div class="pill pill-blue">有效计分 {s['scored_pass_rate']:.1f}%（{s['passed']}/{s['scored']}）</div>
  </div>
  <div class="grid2">
    <div class="col">
      <div class="card">
        <div class="card-title">环境与评测配置</div>
        <table>
          <tr><th>配置项</th><th>参数值</th></tr>
          <tr><td>评测日期 / 框架</td><td>2026-12-15 ~ 16 · Harbor 0.28.0 + Docker 29.10.1</td></tr>
          <tr><td>Forge 二进制</td><td>v1.0.0（零 CGO 静态 Linux amd64）</td></tr>
          <tr><td>适配器与参数</td><td class="mono">max_turns=64 · thinking=medium · approval=never</td></tr>
          <tr><td>沙箱策略</td><td>外层 Docker 隔离，内层 sandbox=false（修复 apt 只读）</td></tr>
          <tr><td>超时与网关</td><td>agent-timeout-multiplier=2.0 · 本地网关 127.0.0.1:3425</td></tr>
        </table>
      </div>
      <div class="card" style="flex:1;">
        <div class="card-title">总体与阶段汇总</div>
        <div class="kpi-mini">
          <div class="mini-box"><div class="mini-lbl">全量 PASS@1</div><div class="mini-val" style="color:#059669">{s['overall_pass_rate']:.1f}%</div></div>
          <div class="mini-box"><div class="mini-lbl">总费用 (USD)</div><div class="mini-val" style="color:#7C3AED">${s['cost_usd']:.2f}</div></div>
          <div class="mini-box"><div class="mini-lbl">均题费用 / 中位数</div><div class="mini-val">${s['mean_cost_per_task_usd']:.2f} / ${s['median_cost_per_task_usd']:.2f}</div></div>
        </div>
        <table>
          <tr><th>批次 / 模型后缀</th><th class="num">题数</th><th class="num">通过</th><th class="num">Pass@1</th><th class="num">Tokens (入/出)</th><th class="num">费用</th></tr>
          <tr><td><strong>全量合并</strong></td><td class="num">89</td><td class="num">62</td><td class="num"><strong>69.7%</strong></td><td class="num">103.0M / 2.57M</td><td class="num"><strong>$21.58</strong></td></tr>
          <tr><td>DeepSeek v4.1 Flash (1017)</td><td class="num">{m1['tasks']}</td><td class="num">{m1['passed']}</td><td class="num">{m1['overall_pass_rate']:.1f}%</td><td class="num">{_fmt_tok(m1['input_tokens'])} / {_fmt_tok(m1['output_tokens'])}</td><td class="num">${m1['cost_usd']:.2f}</td></tr>
          <tr><td>DeepSeek v4.1 Flash (1214)</td><td class="num">{m2['tasks']}</td><td class="num">{m2['passed']}</td><td class="num">{m2['overall_pass_rate']:.1f}%</td><td class="num">{_fmt_tok(m2['input_tokens'])} / {_fmt_tok(m2['output_tokens'])}</td><td class="num">${m2['cost_usd']:.2f}</td></tr>
        </table>
      </div>
    </div>
    <div class="col">
      <div class="card">
        <div class="card-title">失败与异常归因（24 题 FAIL + 3 题超时未计分）</div>
        <ul class="bullets">
          <li><strong>1. 撞 64 轮上限（{fail_max} 题 FAIL + {pass_max} 题带伤 PASS）</strong>：占全部失败的 <strong>{fail_max/s['failed_scored']*100:.1f}%</strong>，集中于编译/训练/内核构建类长程任务。</li>
          <li><strong>2. 正常退出未过 Verifier（{fail_clean} 题）</strong>：如 adaptive-rejection-sampler、configure-git-webserver、dna-assembly 等。</li>
          <li><strong>3. Agent 超时或异常（{fail_err} 题 FAIL + {err_unscored} 题未计分）</strong>：含 2 题 VerifierTimeoutError、1 题 AgentTimeoutError。</li>
          <li><strong>优化方向</strong>：① 放宽默认 max_turns 至 96/128；② 接入 Prompt Cache（当前 0 命中）降本；③ 复盘高耗能 FAIL 题日志。</li>
        </ul>
      </div>
      <div class="card" style="flex:1;">
        <div class="card-title">高成本 Top-5 任务</div>
        <table>
          <tr><th>任务名</th><th>状态</th><th class="num">Tokens (入/出)</th><th class="num">费用</th></tr>
          {top5_rows}
        </table>
      </div>
    </div>
  </div>
  <div class="footer">
    <span>Forge v1.0.0 · Terminal-Bench 2.0 外部基准评测</span>
    <span>Slide 2 / 4 · 配置、汇总与归因</span>
  </div>
</div>
</body></html>"""


def _render_task_columns(chunk: list[dict], start_idx: int) -> str:
    cols = [chunk[0:15], chunk[15:30], chunk[30:45]]
    col_html = []
    offset = start_idx
    for col in cols:
        rows = []
        for idx_in_col, t in enumerate(col):
            num = offset + idx_in_col
            dur = f"{t['duration_sec']:.0f}s" if t["duration_sec"] is not None else "-"
            rows.append(
                f"<tr><td class='num' style='color:#64748B'>{num}</td>"
                f"<td class='mono'>{html.escape(t['task'])}</td>"
                f"<td>{_badge(t['status'])}</td>"
                f"<td class='num'>${t['cost_usd']:.2f}</td>"
                f"<td class='num' style='color:#475569'>{dur}</td></tr>"
            )
        offset += len(col)
        col_html.append(
            "<div class='card' style='padding:8px 10px;'><table>"
            "<tr><th class='num'>#</th><th>任务</th><th>状态</th><th class='num'>费用</th><th class='num'>耗时</th></tr>"
            + "".join(rows)
            + "</table></div>"
        )
    return "".join(col_html)


def render_task_slide(chunk: list[dict], start_idx: int, slide_num: int, title_range: str) -> str:
    cols_html = _render_task_columns(chunk, start_idx)
    return f"""<!DOCTYPE html><html><head><meta charset="utf-8"><style>
{BASE_CSS}
.grid3 {{
  flex: 1;
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  gap: 12px;
  min-height: 0;
  align-items: start;
}}
th, td {{ padding: 4px 5px; font-size: 10.5px; }}
.mono {{ font-size: 10px; max-width: 195px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }}
</style></head><body>
<div class="slide">
  <div class="header">
    <div>
      <div class="title">全量 89 题逐题评测明细（{title_range}）</div>
      <div class="subtitle">Terminal-Bench 2.0 · 按任务名称字母序排列 · 含状态、单题费用与运行耗时</div>
    </div>
    <div class="pill">62 PASS · 24 FAIL · 3 TIMEOUT</div>
  </div>
  <div class="grid3">
    {cols_html}
  </div>
  <div class="footer">
    <span>Forge v1.0.0 · DeepSeek v4.1 Flash · Harbor 0.28.0</span>
    <span>Slide {slide_num} / 4 · 逐题明细（{title_range}）</span>
  </div>
</div>
</body></html>"""


def render_conclusions_and_config(data: dict) -> str:
    s = data["summary"]
    fb = s["failure_breakdown"]
    fail_max = len(fb["fail_max_turns_exceeded"])
    pass_max = len(fb["pass_with_max_turns_exceeded"])
    fail_clean = len(fb["fail_verifier_after_normal_exit"])
    fail_err = len(fb["fail_agent_timeout_or_error"])
    total_tok_m = (s["input_tokens"] + s["output_tokens"]) / 1_000_000.0
    in_m = s["input_tokens"] / 1_000_000.0
    out_m = s["output_tokens"] / 1_000_000.0

    return f"""<!DOCTYPE html><html><head><meta charset="utf-8"><style>
{BASE_CSS}
.kpi-strip {{
  display: grid;
  grid-template-columns: repeat(4, 1fr);
  gap: 12px;
  margin-bottom: 14px;
}}
.kpi-card {{
  background: #FFFFFF;
  border: 1px solid #E2E8F0;
  border-radius: 12px;
  padding: 12px 16px;
}}
.kpi-lbl {{ font-size: 10px; font-weight: 700; color: #64748B; letter-spacing: 0.4px; }}
.kpi-val {{ font-size: 26px; font-weight: 700; margin: 2px 0; }}
.kpi-sub {{ font-size: 10.5px; color: #475569; }}
.grid2 {{
  flex: 1;
  display: grid;
  grid-template-columns: 1.05fr 0.95fr;
  gap: 14px;
  min-height: 0;
}}
.conc-list {{ display: flex; flex-direction: column; gap: 10px; }}
.conc-item {{
  background: #F8FAFC;
  border: 1px solid #E2E8F0;
  border-left: 4px solid #0F766E;
  border-radius: 8px;
  padding: 10px 12px;
}}
.conc-item-title {{ font-size: 12.5px; font-weight: 700; color: #0F172A; margin-bottom: 3px; }}
.conc-item-desc {{ font-size: 11px; line-height: 1.5; color: #334155; }}
.cfg-table th, .cfg-table td {{ padding: 6.5px 8px; font-size: 11.2px; }}
</style></head><body>
<div class="slide">
  <div class="header">
    <div>
      <div class="title">Forge v1.0.0 · Terminal-Bench 2.0 评测结论与环境配置</div>
      <div class="subtitle">全量 89 题外部权威沙箱基准 · DeepSeek v4.1 Flash · Harbor 0.28.0</div>
    </div>
    <div class="pill">官方 Pass@1：{s['overall_pass_rate']:.1f}%（{s['passed']}/{s['tasks']}）</div>
  </div>

  <div class="kpi-strip">
    <div class="kpi-card">
      <div class="kpi-lbl">OFFICIAL PASS@1</div>
      <div class="kpi-val" style="color:#0F766E">{s['overall_pass_rate']:.1f}%</div>
      <div class="kpi-sub">{s['passed']} / {s['tasks']} tasks（全量口径）</div>
    </div>
    <div class="kpi-card">
      <div class="kpi-lbl">SCORED PASS RATE</div>
      <div class="kpi-val" style="color:#2563EB">{s['scored_pass_rate']:.1f}%</div>
      <div class="kpi-sub">{s['passed']} / {s['scored']} scored（剔除 3 题超时）</div>
    </div>
    <div class="kpi-card">
      <div class="kpi-lbl">TOTAL COST</div>
      <div class="kpi-val" style="color:#7C3AED">${s['cost_usd']:.2f}</div>
      <div class="kpi-sub">均值 ${s['mean_cost_per_task_usd']:.2f}/题 · 中位数 ${s['median_cost_per_task_usd']:.2f}/题</div>
    </div>
    <div class="kpi-card">
      <div class="kpi-lbl">TOTAL TOKENS</div>
      <div class="kpi-val" style="color:#0F172A">{total_tok_m:.1f}M</div>
      <div class="kpi-sub">{in_m:.1f}M input · {out_m:.2f}M output（0 cache）</div>
    </div>
  </div>

  <div class="grid2">
    <div class="card">
      <div class="card-title">评测结论（结论先行）</div>
      <div class="conc-list">
        <div class="conc-item" style="border-left-color:#059669;">
          <div class="conc-item-title">1. 全量通过率 69.7%（62 / 89），落入高区分度非饱和区间</div>
          <div class="conc-item-desc">剔除 3 题运行时/验证器超时未出分后，有效计分通过率为 <strong>72.1%（62 / 86）</strong>，成功脱离内置 18 题 100% 饱和区，建立可对比的外部基准。</div>
        </div>
        <div class="conc-item" style="border-left-color:#F97316;">
          <div class="conc-item-title">2. 失败结构：45.8% 的 FAIL 撞到 64 轮上限</div>
          <div class="conc-item-desc">24 题 FAIL 中有 <strong>{fail_max} 题</strong> 撞 <code>max_turns=64</code> 上限未能收尾（另有 {pass_max} 题撞上限但产物已通过验证）；{fail_clean} 题正常退出未过 Verifier；{fail_err} 题超时/异常失败。</div>
        </div>
        <div class="conc-item" style="border-left-color:#7C3AED;">
          <div class="conc-item-title">3. 成本控制优异：89 题合计 $21.58</div>
          <div class="conc-item-desc">共消耗 103.0M input / 2.57M output tokens（cache 命中 0），均值 <strong>$0.2425/题</strong>、中位数仅 <strong>$0.1012/题</strong>。</div>
        </div>
        <div class="conc-item" style="border-left-color:#2563EB;">
          <div class="conc-item-title">4. 容器内层沙箱问题已修复</div>
          <div class="conc-item-desc">初测发现 Linux 默认 Landlock/bwrap 会锁死容器内 <code>/var/lib/apt</code>，已在 <code>ForgeAgent</code> 中默认关闭内层沙箱（<code>sandbox=false</code>）彻底解决。</div>
        </div>
      </div>
    </div>

    <div class="card">
      <div class="card-title">环境与评测配置</div>
      <table class="cfg-table">
        <tr><th style="width:28%;">配置项</th><th>参数值</th></tr>
        <tr><td>评测日期</td><td>2026-12-15 ~ 2026-12-16</td></tr>
        <tr><td>Forge 版本</td><td><code>v1.0.0</code>（零 CGO 静态 Linux amd64 二进制）</td></tr>
        <tr><td>评测框架</td><td>Harbor <code>0.28.0</code> + Docker Desktop <code>29.10.1</code></td></tr>
        <tr><td>适配器</td><td class="mono">eval.harbor.forge_agent:ForgeAgent</td></tr>
        <tr><td>数据集</td><td><code>terminal-bench@2.0</code>（全量 89 题，N=1）</td></tr>
        <tr><td>模型</td><td>DeepSeek v4.1 Flash（<code>openkodo/deepseek-v4.1-flash</code>）</td></tr>
        <tr><td>接口地址</td><td><code>127.0.0.1:3425/v1</code>（容器内映射 <code>host.docker.internal</code>）</td></tr>
        <tr><td>Agent 参数</td><td><code>max_turns=64</code> · <code>thinking=medium</code> · <code>approval=never</code></td></tr>
        <tr><td>工具与沙箱</td><td><code>sandbox=false</code> · <code>run_code=false</code> · <code>defer_tools=false</code></td></tr>
        <tr><td>超时倍率</td><td><code>--agent-timeout-multiplier 2.0</code>（重型镜像串行补跑 <code>2.0</code>）</td></tr>
      </table>
    </div>
  </div>

  <div class="footer">
    <span>Forge v1.0.0 · Terminal-Bench 2.0 外部基准评测报告 · 2026-12-16</span>
    <span>评测结论与环境配置总览</span>
  </div>
</div>
</body></html>"""


def render_full_scroll(data: dict, chart_b64: str) -> str:
    s = data["summary"]
    tasks = data["tasks"]
    m1 = s["by_model"]["openkodo/deepseek-v4.1-flash-1017"]
    m2 = s["by_model"]["openkodo/deepseek-v4.1-flash-1214"]

    rows = []
    for idx, t in enumerate(tasks, 1):
        dur = f"{t['duration_sec']:.1f}s" if t["duration_sec"] is not None else "-"
        note = t["exception"] or t["forge_error"] or "—"
        if len(note) > 48:
            note = note[:45] + "..."
        rows.append(
            f"<tr><td class='num'>{idx}</td><td class='mono'>{html.escape(t['task'])}</td>"
            f"<td>{_badge(t['status'])}</td>"
            f"<td class='num'>{t['input_tokens']:,}</td>"
            f"<td class='num'>{t['output_tokens']:,}</td>"
            f"<td class='num'>${t['cost_usd']:.4f}</td>"
            f"<td class='num'>{dur}</td>"
            f"<td style='color:#475569;font-size:10.5px'>{html.escape(note)}</td></tr>"
        )

    return f"""<!DOCTYPE html><html><head><meta charset="utf-8"><style>
{BASE_CSS}
body {{ padding: 36px 48px; width: 1440px; }}
.section {{ margin-bottom: 22px; }}
.chart-img {{ width: 100%; border-radius: 10px; border: 1px solid #E2E8F0; }}
th, td {{ padding: 6px 8px; font-size: 11.5px; }}
</style></head><body>
  <div class="header section">
    <div>
      <div class="title" style="font-size:28px;">Terminal-Bench 2.0 外部基准评测报告（Forge v1.0.0）</div>
      <div class="subtitle" style="font-size:14px;">2026-12-15 ~ 2026-12-16 · DeepSeek v4.1 Flash · Harbor 0.28.0 · Docker 29.10.1 · 全量 89 题</div>
    </div>
    <div class="pill" style="font-size:14px;padding:8px 18px;">官方 Pass@1：69.7%（62 / 89）</div>
  </div>

  <div class="section">
    <img class="chart-img" src="data:image/png;base64,{chart_b64}" />
  </div>

  <div class="card section">
    <div class="card-title" style="font-size:16px;">总体与分模型汇总</div>
    <table>
      <tr><th>范围</th><th class="num">题数</th><th class="num">通过</th><th class="num">有效计分</th><th class="num">全量 Pass@1</th><th class="num">计分 Pass@1</th><th class="num">Input Tokens</th><th class="num">Output Tokens</th><th class="num">费用 (USD)</th></tr>
      <tr><td><strong>全量合并（89 题）</strong></td><td class="num">89</td><td class="num">62</td><td class="num">86</td><td class="num"><strong>69.7%</strong></td><td class="num"><strong>72.1%</strong></td><td class="num">{s['input_tokens']:,}</td><td class="num">{s['output_tokens']:,}</td><td class="num"><strong>${s['cost_usd']:.4f}</strong></td></tr>
      <tr><td>DeepSeek v4.1 Flash (1017)</td><td class="num">{m1['tasks']}</td><td class="num">{m1['passed']}</td><td class="num">{m1['scored']}</td><td class="num">{m1['overall_pass_rate']:.1f}%</td><td class="num">{m1['scored_pass_rate']:.1f}%</td><td class="num">{m1['input_tokens']:,}</td><td class="num">{m1['output_tokens']:,}</td><td class="num">${m1['cost_usd']:.4f}</td></tr>
      <tr><td>DeepSeek v4.1 Flash (1214)</td><td class="num">{m2['tasks']}</td><td class="num">{m2['passed']}</td><td class="num">{m2['scored']}</td><td class="num">{m2['overall_pass_rate']:.1f}%</td><td class="num">{m2['scored_pass_rate']:.1f}%</td><td class="num">{m2['input_tokens']:,}</td><td class="num">{m2['output_tokens']:,}</td><td class="num">${m2['cost_usd']:.4f}</td></tr>
    </table>
  </div>

  <div class="card section">
    <div class="card-title" style="font-size:16px;">全量 89 题逐题明细</div>
    <table>
      <tr><th class="num">#</th><th>任务</th><th>状态</th><th class="num">Input Tokens</th><th class="num">Output Tokens</th><th class="num">费用 (USD)</th><th class="num">耗时</th><th>异常 / 备注</th></tr>
      {''.join(rows)}
    </table>
  </div>
</body></html>"""


def _chrome_screenshot(html_path: Path, out_png: Path, width: int, height: int, scale: float) -> None:
    cmd = [
        CHROME_PATH,
        "--headless=new",
        "--disable-gpu",
        "--hide-scrollbars",
        f"--force-device-scale-factor={scale}",
        f"--window-size={width},{height}",
        f"--screenshot={out_png}",
        html_path.as_uri(),
    ]
    res = subprocess.run(cmd, capture_output=True, text=True, check=False)
    if res.returncode != 0 or not out_png.is_file():
        raise RuntimeError(f"Chrome screenshot failed ({res.returncode}): {res.stderr}")


def _trim_bottom_bg(png_path: Path, bg_rgb: tuple[int, int, int] = (248, 250, 252), pad_px: int = 60) -> None:
    img = Image.open(png_path).convert("RGB")
    w, h = img.size
    px = img.load()
    last_y = h - 1
    for y in range(h - 1, -1, -1):
        row_has_content = False
        for x in range(0, w, 4):
            r, g, b = px[x, y]
            if abs(r - bg_rgb[0]) > 3 or abs(g - bg_rgb[1]) > 3 or abs(b - bg_rgb[2]) > 3:
                row_has_content = True
                break
        if row_has_content:
            last_y = y
            break
    crop_h = min(h, last_y + pad_px)
    if crop_h < h:
        img.crop((0, 0, w, crop_h)).save(png_path)


def main() -> None:
    repo_root = Path(__file__).resolve().parents[2]
    data_path = repo_root / "docs" / "eval-baselines" / "terminal-bench-2.0-v1.0.0.json"
    chart_png = repo_root / "docs" / "eval-baselines" / "terminal-bench-2.0-v1.0.0.png"
    out_dir = repo_root / "docs" / "eval-baselines" / "promo-images"
    out_dir.mkdir(parents=True, exist_ok=True)

    data = json.loads(data_path.read_text(encoding="utf-8"))
    chart_b64 = base64.b64encode(chart_png.read_bytes()).decode("ascii")
    tasks = data["tasks"]

    pages = [
        ("01-overview.png", render_slide_01(data["summary"], chart_b64), 1280, 720, 2.0, False),
        ("02-summary-and-analysis.png", render_slide_02(data), 1280, 720, 2.0, False),
        ("03-tasks-1-45.png", render_task_slide(tasks[:45], 1, 3, "#1 – #45"), 1280, 720, 2.0, False),
        ("04-tasks-46-89.png", render_task_slide(tasks[45:], 46, 4, "#46 – #89"), 1280, 720, 2.0, False),
        ("05-conclusions-and-config.png", render_conclusions_and_config(data), 1280, 720, 2.0, False),
        ("full-report-long.png", render_full_scroll(data, chart_b64), 1440, 4200, 1.5, True),
    ]

    with tempfile.TemporaryDirectory(prefix="tb2-promo-") as tmp:
        tmp_dir = Path(tmp)
        for fname, html_str, w, h, scale, trim in pages:
            html_file = tmp_dir / f"{fname}.html"
            out_file = out_dir / fname
            html_file.write_text(html_str, encoding="utf-8")
            _chrome_screenshot(html_file, out_file, w, h, scale)
            if trim:
                _trim_bottom_bg(out_file)
            with Image.open(out_file) as im:
                print(f"Generated {out_file} ({im.size[0]}x{im.size[1]})")


if __name__ == "__main__":
    main()
