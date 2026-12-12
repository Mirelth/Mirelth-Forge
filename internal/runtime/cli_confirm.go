package runtime

import (
	"bufio"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

func PromptInteractiveConfirm(in io.Reader, out io.Writer) tools.ConfirmFunc {
	br := bufio.NewReader(in)
	var mu sync.Mutex
	return func(req tools.ApprovalPrompt) tools.ApprovalChoice {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintf(out, i18n.T("\n\x1b[33;1m⚠ 需要授权：%s %s\x1b[0m\n"), req.ToolName, req.Detail)
		if req.Preview != "" {
			lines := strings.Split(req.Preview, "\n")
			if len(lines) > 20 {
				lines = append(lines[:20], fmt.Sprintf(i18n.T("… 省略其余 %d 行"), len(lines)-20))
			}
			for _, l := range lines {
				fmt.Fprintf(out, "  %s\n", l)
			}
		}
		ruleHint := i18n.T("a 本次不记忆")
		saveHint := ""
		if req.Rule != nil {
			ruleHint = fmt.Sprintf(i18n.T("a 本会话允许 %s"), req.Rule.Label)
			saveHint = i18n.T(" / s 持久化到项目")
		}
		fmt.Fprintf(out, i18n.T("\x1b[33m[y]允许 / [n]拒绝 / [%s]%s > \x1b[0m"), ruleHint, saveHint)
		line, _ := br.ReadString('\n')
		ans := strings.ToLower(strings.TrimSpace(line))
		switch ans {
		case "y", "yes", "":
			return tools.ChoiceYes
		case "a", "always":
			return tools.ChoiceAlways
		case "s", "save":
			return tools.ChoicePersist
		default:
			return tools.ChoiceNo
		}
	}
}
