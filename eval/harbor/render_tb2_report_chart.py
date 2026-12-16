from __future__ import annotations

import json
from pathlib import Path

import matplotlib

matplotlib.use("Agg")
import matplotlib.pyplot as plt
from matplotlib.patches import FancyBboxPatch


def main() -> None:
    repo_root = Path(__file__).resolve().parents[2]
    data_path = repo_root / "docs" / "eval-baselines" / "terminal-bench-2.0-v1.0.0.json"
    out_png = repo_root / "docs" / "eval-baselines" / "terminal-bench-2.0-v1.0.0.png"
    out_svg = repo_root / "docs" / "eval-baselines" / "terminal-bench-2.0-v1.0.0.svg"

    data = json.loads(data_path.read_text(encoding="utf-8"))
    summary = data["summary"]
    tasks = data["tasks"]
    fb = summary["failure_breakdown"]

    total = summary["tasks"]
    passed = summary["passed"]
    scored = summary["scored"]

    pass_max_turns = len(fb["pass_with_max_turns_exceeded"])
    pass_clean = passed - pass_max_turns
    fail_max_turns = len(fb["fail_max_turns_exceeded"])
    fail_other = len(fb["fail_verifier_after_normal_exit"]) + len(fb["fail_agent_timeout_or_error"])
    err_timeout = len(fb["unscored_timeout_errors"])

    # Cost buckets
    buckets = [
        ("< $0.05", 0.0, 0.05),
        ("$0.05–$0.15", 0.05, 0.15),
        ("$0.15–$0.50", 0.15, 0.50),
        ("> $0.50", 0.50, float("inf")),
    ]
    bucket_labels = []
    bucket_pass = []
    bucket_fail = []
    for label, lo, hi in buckets:
        in_b = [t for t in tasks if lo <= t["cost_usd"] < hi]
        p_cnt = sum(1 for t in in_b if t["status"] == "PASS")
        f_cnt = len(in_b) - p_cnt
        bucket_labels.append(label)
        bucket_pass.append(p_cnt)
        bucket_fail.append(f_cnt)

    plt.rcParams["font.sans-serif"] = ["Segoe UI", "DejaVu Sans", "Arial"]
    plt.rcParams["text.parse_math"] = False
    plt.rcParams["axes.edgecolor"] = "#CBD5E1"
    plt.rcParams["axes.linewidth"] = 0.8

    fig = plt.figure(figsize=(16, 9.6), dpi=200, facecolor="#F8FAFC")
    # Background canvas
    bg_ax = fig.add_axes([0, 0, 1, 1], facecolor="#F8FAFC")
    bg_ax.set_xlim(0, 1)
    bg_ax.set_ylim(0, 1)
    bg_ax.axis("off")

    # Header
    bg_ax.text(
        0.04, 0.935,
        "Forge v1.0.0  \u00b7  Terminal-Bench 2.0 Benchmark",
        fontsize=24, fontweight="bold", color="#0F172A", va="center",
    )
    bg_ax.text(
        0.04, 0.892,
        "DeepSeek v4.1 Flash  \u00b7  Harbor 0.28.0  \u00b7  Full 89 Tasks (Pass@1, N=1)",
        fontsize=12.5, color="#475569", va="center",
    )
    # Badge on top right
    badge = FancyBboxPatch(
        (0.815, 0.895), 0.145, 0.045,
        boxstyle="round,pad=0.008,rounding_size=0.012",
        facecolor="#DCFCE7", edgecolor="#86EFAC", linewidth=1.2,
    )
    bg_ax.add_patch(badge)
    bg_ax.text(
        0.8875, 0.9175,
        "69.7% Official Pass@1",
        fontsize=11.5, fontweight="bold", color="#166534", ha="center", va="center",
    )

    # 4 KPI Cards
    total_tok_m = (summary["input_tokens"] + summary["output_tokens"]) / 1_000_000.0
    in_m = summary["input_tokens"] / 1_000_000.0
    out_m = summary["output_tokens"] / 1_000_000.0
    kpis = [
        ("OFFICIAL PASS@1", f"{summary['overall_pass_rate']:.1f}%", f"{passed} / {total} tasks", "#0F766E"),
        ("SCORED PASS RATE", f"{summary['scored_pass_rate']:.1f}%", f"{passed} / {scored} scored (excl. 3 timeouts)", "#2563EB"),
        ("TOTAL COST", f"${summary['cost_usd']:.2f}", f"${summary['mean_cost_per_task_usd']:.2f} avg \u00b7 ${summary['median_cost_per_task_usd']:.2f} median", "#7C3AED"),
        ("TOTAL TOKENS", f"{total_tok_m:.1f}M", f"{in_m:.1f}M input \u00b7 {out_m:.2f}M output", "#0F172A"),
    ]
    card_w = 0.215
    gap = 0.02
    start_x = 0.04
    for idx, (title, value, sub, accent) in enumerate(kpis):
        x0 = start_x + idx * (card_w + gap)
        card = FancyBboxPatch(
            (x0, 0.705), card_w, 0.145,
            boxstyle="round,pad=0.006,rounding_size=0.014",
            facecolor="#FFFFFF", edgecolor="#E2E8F0", linewidth=1.2,
        )
        bg_ax.add_patch(card)
        bg_ax.text(x0 + 0.015, 0.822, title, fontsize=9.5, fontweight="bold", color="#64748B", va="center")
        bg_ax.text(x0 + 0.015, 0.768, value, fontsize=25, fontweight="bold", color=accent, va="center")
        bg_ax.text(x0 + 0.015, 0.722, sub, fontsize=9.5, color="#475569", va="center")

    # Bottom panel cards
    left_card = FancyBboxPatch(
        (0.04, 0.085), 0.445, 0.585,
        boxstyle="round,pad=0.006,rounding_size=0.014",
        facecolor="#FFFFFF", edgecolor="#E2E8F0", linewidth=1.2,
    )
    right_card = FancyBboxPatch(
        (0.515, 0.085), 0.445, 0.585,
        boxstyle="round,pad=0.006,rounding_size=0.014",
        facecolor="#FFFFFF", edgecolor="#E2E8F0", linewidth=1.2,
    )
    bg_ax.add_patch(left_card)
    bg_ax.add_patch(right_card)

    bg_ax.text(0.058, 0.640, "Outcome Breakdown (89 Tasks)", fontsize=13.5, fontweight="bold", color="#0F172A", va="center")
    bg_ax.text(0.058, 0.610, "45.8% of failures (11/24) hit the 64-turn limit", fontsize=10, color="#64748B", va="center")

    bg_ax.text(0.533, 0.640, "Cost Distribution & Pass Rate by Cost Tier", fontsize=13.5, fontweight="bold", color="#0F172A", va="center")
    bg_ax.text(0.533, 0.610, "Stacked task counts with per-tier Pass@1 rate", fontsize=10, color="#64748B", va="center")

    # Left subplot: Horizontal bar chart
    ax1 = fig.add_axes([0.195, 0.135, 0.27, 0.43], facecolor="#FFFFFF")
    cats = [
        "ERROR (Timeout)",
        "FAIL (Verifier / Other)",
        "FAIL (64-turn cap)",
        "PASS (64-turn cap)",
        "PASS (Clean)",
    ]
    vals = [err_timeout, fail_other, fail_max_turns, pass_max_turns, pass_clean]
    colors = ["#94A3B8", "#EF4444", "#F97316", "#34D399", "#059669"]

    bars = ax1.barh(cats, vals, color=colors, height=0.56, edgecolor="none")
    ax1.set_xlim(0, max(vals) * 1.28)
    ax1.spines["top"].set_visible(False)
    ax1.spines["right"].set_visible(False)
    ax1.spines["left"].set_color("#CBD5E1")
    ax1.spines["bottom"].set_color("#CBD5E1")
    ax1.tick_params(axis="y", labelsize=10, colors="#1E293B", length=0)
    ax1.tick_params(axis="x", labelsize=9.5, colors="#64748B")
    ax1.xaxis.grid(True, linestyle="--", alpha=0.45, color="#CBD5E1")
    ax1.set_axisbelow(True)

    for bar, v in zip(bars, vals):
        pct = v / total * 100.0
        ax1.text(
            v + 1.0, bar.get_y() + bar.get_height() / 2,
            f"{v}  ({pct:.1f}%)",
            va="center", ha="left", fontsize=10, fontweight="bold", color="#1E293B",
        )

    # Right subplot: Stacked vertical bars by cost tier
    ax2 = fig.add_axes([0.565, 0.145, 0.375, 0.415], facecolor="#FFFFFF")
    x = list(range(len(bucket_labels)))
    b_pass = ax2.bar(x, bucket_pass, width=0.52, color="#10B981", label="PASS (Reward = 1.0)")
    b_fail = ax2.bar(x, bucket_fail, bottom=bucket_pass, width=0.52, color="#F87171", label="FAIL / ERROR")

    max_h = max(p + f for p, f in zip(bucket_pass, bucket_fail))
    ax2.set_ylim(0, max_h * 1.26)
    ax2.set_xticks(x)
    ax2.set_xticklabels(bucket_labels, fontsize=10, color="#1E293B")
    ax2.set_ylabel("Tasks", fontsize=10, color="#475569")
    ax2.spines["top"].set_visible(False)
    ax2.spines["right"].set_visible(False)
    ax2.spines["left"].set_color("#CBD5E1")
    ax2.spines["bottom"].set_color("#CBD5E1")
    ax2.tick_params(axis="y", labelsize=9.5, colors="#64748B")
    ax2.yaxis.grid(True, linestyle="--", alpha=0.45, color="#CBD5E1")
    ax2.set_axisbelow(True)
    ax2.legend(loc="upper right", frameon=True, facecolor="#F8FAFC", edgecolor="#E2E8F0", fontsize=9.5)

    for xi, p, f in zip(x, bucket_pass, bucket_fail):
        tot_b = p + f
        rate = (p / tot_b * 100.0) if tot_b else 0.0
        ax2.text(
            xi, tot_b + 0.9,
            f"{p}/{tot_b} ({rate:.0f}%)",
            ha="center", va="bottom", fontsize=10, fontweight="bold", color="#0F172A",
        )

    # Footer
    bg_ax.text(
        0.04, 0.038,
        "Config: max_turns=64  \u00b7  thinking=medium  \u00b7  approval=never  \u00b7  sandbox=false  \u00b7  agent-timeout-multiplier=2.0  \u00b7  2026-12-16",
        fontsize=9.5, color="#64748B", va="center",
    )

    fig.savefig(out_png, dpi=200)
    fig.savefig(out_svg)
    plt.close(fig)
    print("Generated:", out_png, out_svg)


if __name__ == "__main__":
    main()
