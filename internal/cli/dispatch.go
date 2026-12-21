package cli

import (
	"flag"
	"fmt"
)

// cmdDispatch 查看/开关全局任务分摊。off 进入 draining，存量池任务跑完后自动 off。
func cmdDispatch(args []string) error {
	fs := flag.NewFlagSet("dispatch", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	parseArgs(fs, args)
	c, err := g.client()
	if err != nil {
		return err
	}
	ctx, cancel := g.ctx()
	defer cancel()

	action := ""
	if fs.NArg() > 0 {
		action = fs.Arg(0)
	}
	switch action {
	case "":
		st, err := c.DispatchStatus(ctx)
		if err != nil {
			return err
		}
		if g.json {
			return emitJSON(st)
		}
		fmt.Printf("任务分摊：%s  排队=%d 运行=%d\n", st.State, st.Queued, st.Running)
		return nil
	case "on", "off":
		st, err := c.SetDispatch(ctx, action)
		if err != nil {
			return err
		}
		if g.json {
			return emitJSON(st)
		}
		fmt.Printf("任务分摊：%s  排队=%d 运行=%d\n", st.State, st.Queued, st.Running)
		return nil
	default:
		return fmt.Errorf("用法：farm dispatch [on|off] [--json]")
	}
}
