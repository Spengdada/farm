using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.Drawing;
using System.Drawing.Drawing2D;
using System.IO;
using System.Threading;
using System.Windows.Forms;
using WinTimer = System.Windows.Forms.Timer;

namespace FarmManager
{
    class ManagerForm : RoundedForm
    {
        readonly TrayContext tray;
        readonly List<ButtonSpec> buttons = new List<ButtonSpec>();
        readonly List<ToggleSpec> toggles = new List<ToggleSpec>();
        readonly List<LinkSpec> links = new List<LinkSpec>();

        ButtonSpec btnOpen, btnStart, btnStop, btnRestart, btnReveal, btnCopy, btnClose;
        ToggleSpec tgAuto, tgTray;
        LinkSpec lnkUninstall, lnkLog;

        ServiceApi.Info status;
        bool busy;
        string busyText = "";
        string notice = "";
        bool noticeOk = true;
        DateTime noticeUntil = DateTime.MinValue;
        bool revealed;
        readonly WinTimer poll;
        readonly WinTimer anim;
        int animStep;

        public ManagerForm(TrayContext tray)
        {
            this.tray = tray;
            Text = "全端总控 · 控制中心";
            Icon = Ui.LoadAppIcon();
            SetLogicalSize(480, 684);
            Radius = 22f;
            ShowInTaskbar = true;
            AppConfig.Load();
            BuildLayout();
            LoadStatus();
            poll = new WinTimer();
            poll.Interval = 2500;
            poll.Tick += delegate { LoadStatus(); };
            poll.Start();
            Opacity = 0;
            anim = new WinTimer();
            anim.Interval = 16;
            anim.Tick += delegate
            {
                animStep++;
                double v = Math.Min(1.0, animStep / 12.0);
                Opacity = v;
                if (v >= 1.0) anim.Stop();
                Invalidate();
            };
            anim.Start();
        }

        void BuildLayout()
        {
            float w = W;
            float right = w - 22;

            btnClose = new ButtonSpec();
            btnClose.Rect = new RectangleF(right - 30, 20, 30, 30);
            btnClose.Kind = "quiet";
            btnClose.Text = "✕";
            btnClose.Click = delegate { HideToTray(); };
            buttons.Add(btnClose);

            btnOpen = new ButtonSpec();
            btnOpen.Rect = new RectangleF(22, 258, w - 44, 44);
            btnOpen.Text = "打开控制台";
            btnOpen.Kind = "primary";
            btnOpen.Click = delegate { OpenConsole(); };
            buttons.Add(btnOpen);

            float gap = 8;
            float bw = (w - 44 - gap * 2) / 3f;
            btnStart = new ButtonSpec();
            btnStart.Rect = new RectangleF(22, 314, bw, 38);
            btnStart.Text = "启动";
            btnStart.Click = delegate { DoService("正在启动服务…", delegate { ServiceApi.Start(); }); };
            buttons.Add(btnStart);

            btnStop = new ButtonSpec();
            btnStop.Rect = new RectangleF(22 + bw + gap, 314, bw, 38);
            btnStop.Text = "停止";
            btnStop.Click = delegate { DoService("正在停止服务…", delegate { ServiceApi.Stop(); }); };
            buttons.Add(btnStop);

            btnRestart = new ButtonSpec();
            btnRestart.Rect = new RectangleF(22 + (bw + gap) * 2, 314, bw, 38);
            btnRestart.Text = "重启";
            btnRestart.Click = delegate { DoService("正在重启服务…", delegate { ServiceApi.Restart(); }); };
            buttons.Add(btnRestart);

            tgAuto = new ToggleSpec();
            tgAuto.Rect = new RectangleF(34, 374, w - 68, 50);
            tgAuto.Title = "开机自启";
            tgAuto.Desc = "系统启动时自动拉起控制台服务";
            tgAuto.Changed = delegate(bool on)
            {
                DoService(on ? "正在开启开机自启…" : "正在关闭开机自启…",
                    delegate { ServiceApi.SetAuto(on); });
            };
            toggles.Add(tgAuto);

            tgTray = new ToggleSpec();
            tgTray.Rect = new RectangleF(34, 432, w - 68, 50);
            tgTray.Title = "登录时启动托盘";
            tgTray.Desc = "登录 Windows 后在托盘显示全端总控";
            tgTray.Changed = delegate(bool on)
            {
                try
                {
                    AppConfig.SetTrayAutoStart(on);
                    Notify(on ? "已开启托盘自启" : "已关闭托盘自启", true);
                }
                catch (Exception ex) { Notify(ex.Message, false); }
            };
            toggles.Add(tgTray);

            btnReveal = new ButtonSpec();
            btnReveal.Rect = new RectangleF(right - 132, 532, 58, 30);
            btnReveal.Text = "显示";
            btnReveal.Kind = "secondary";
            btnReveal.Click = delegate
            {
                revealed = !revealed;
                btnReveal.Text = revealed ? "隐藏" : "显示";
                Invalidate();
            };
            buttons.Add(btnReveal);

            btnCopy = new ButtonSpec();
            btnCopy.Rect = new RectangleF(right - 66, 532, 44, 30);
            btnCopy.Text = "复制";
            btnCopy.Kind = "secondary";
            btnCopy.Click = delegate { CopyPassword(); };
            buttons.Add(btnCopy);

            lnkLog = new LinkSpec();
            lnkLog.Rect = new RectangleF(22, H - 38, 90, 24);
            lnkLog.Text = "打开日志";
            lnkLog.Color = Theme.Muted;
            lnkLog.Click = delegate { OpenLog(); };
            links.Add(lnkLog);

            lnkUninstall = new LinkSpec();
            lnkUninstall.Rect = new RectangleF(w - 88, H - 38, 66, 24);
            lnkUninstall.Text = "卸载";
            lnkUninstall.Color = Theme.Err;
            lnkUninstall.Click = delegate { Uninstall(); };
            links.Add(lnkUninstall);
        }

        void HideToTray()
        {
            Hide();
        }

        protected override void OnFormClosing(FormClosingEventArgs e)
        {
            if (e.CloseReason == CloseReason.UserClosing)
            {
                e.Cancel = true;
                Hide();
                return;
            }
            base.OnFormClosing(e);
        }

        public void Reload()
        {
            LoadStatus();
            Invalidate();
        }

        void LoadStatus()
        {
            try
            {
                status = ServiceApi.Query();
                tgAuto.Checked = status.StartType == "auto";
                tgAuto.Enabled = status.Installed && !busy;
                tgTray.Checked = AppConfig.TrayAutoStart();
                bool canAction = status.Installed && !busy;
                btnStart.Enabled = canAction && !status.Running;
                btnStop.Enabled = canAction && status.Running;
                btnRestart.Enabled = canAction && status.Running;
                btnOpen.Enabled = status.Running;
                btnOpen.Kind = status.Running ? "primary" : "secondary";
            }
            catch (Exception ex)
            {
                if (status == null) status = new ServiceApi.Info();
                status.Detail = ex.Message;
            }
            if (IsHandleCreated) Invalidate();
        }

        void DoService(string text, Action action)
        {
            if (busy) return;
            busy = true;
            busyText = text;
            notice = "";
            LoadStatus();
            Invalidate();
            Thread t = new Thread(delegate()
            {
                string err = null;
                try { action(); }
                catch (Exception ex) { err = ex.Message; }
                try
                {
                    BeginInvoke(new Action(delegate()
                    {
                        busy = false;
                        LoadStatus();
                        if (err != null) Notify(err, false);
                        else Notify("操作完成", true);
                        tray.RefreshStatus();
                    }));
                }
                catch { }
            });
            t.IsBackground = true;
            t.Start();
        }

        void Notify(string msg, bool ok)
        {
            notice = msg;
            noticeOk = ok;
            noticeUntil = DateTime.Now.AddSeconds(4);
            Invalidate();
        }

        void OpenConsole()
        {
            if (status == null || !status.Running)
            {
                Notify("服务未启动，先点「启动」", false);
                return;
            }
            try { Process.Start(new ProcessStartInfo(AppConfig.LoginUrl) { UseShellExecute = true }); }
            catch (Exception ex) { Notify(ex.Message, false); }
        }

        void CopyPassword()
        {
            string pw = AppConfig.ReadPassword();
            if (string.IsNullOrEmpty(pw)) { Notify("还没有生成登录密码", false); return; }
            try
            {
                Clipboard.SetText(pw);
                Notify("登录密码已复制", true);
            }
            catch (Exception ex) { Notify("复制失败：" + ex.Message, false); }
        }

        void OpenLog()
        {
            try
            {
                if (File.Exists(AppConfig.LogPath))
                    Process.Start(new ProcessStartInfo(AppConfig.LogPath) { UseShellExecute = true });
                else
                    Notify("还没有日志文件", false);
            }
            catch (Exception ex) { Notify(ex.Message, false); }
        }

        void Uninstall()
        {
            string exe = Path.Combine(AppConfig.InstallDir, "Uninstall.exe");
            if (!File.Exists(exe)) { Notify("找不到卸载程序", false); return; }
            try { Process.Start(new ProcessStartInfo(exe) { UseShellExecute = true }); }
            catch (Exception ex) { Notify(ex.Message, false); }
        }

        protected override void OnPaint(PaintEventArgs e)
        {
            Graphics g = Theme.Prepare(e.Graphics);
            g.ScaleTransform(UiScale, UiScale);
            g.Clear(Theme.Bg);

            float w = W;

            // 标题栏
            Ui.Logo(g, new RectangleF(22, 20, 40, 40));
            using (Font f = Theme.FB(15f))
                Theme.Str(g, "全端总控", f, Theme.Text, new RectangleF(72, 19, 260, 26), StringAlignment.Near, StringAlignment.Center);
            using (Font f = Theme.FB(7.4f))
                Theme.Str(g, "FARM  CONSOLE", f, Theme.Faint, new RectangleF(73, 43, 260, 16), StringAlignment.Near, StringAlignment.Center);
            btnClose.Paint(g);

            // 服务卡片
            RectangleF card = new RectangleF(22, 84, w - 44, 154);
            Theme.Shadow(g, card, 16);
            Theme.DrawRound(g, card, 16, Theme.Card, Theme.Border, 1f);

            using (Font f = Theme.FB(7.6f))
                Theme.Str(g, "控制台服务", f, Theme.Faint, new RectangleF(38, 100, 200, 16), StringAlignment.Near, StringAlignment.Center);

            bool running = status != null && status.Running;
            bool installed = status != null && status.Installed;
            Color orb = running ? Theme.Ok : (installed ? Theme.Err : Theme.Faint);
            using (SolidBrush b = new SolidBrush(running ? Theme.OkSoft : (installed ? Theme.ErrSoft : Theme.Inset)))
                g.FillEllipse(b, 36, 126, 18, 18);
            using (SolidBrush b = new SolidBrush(orb))
                g.FillEllipse(b, 41, 131, 8, 8);

            string stateText = busy ? busyText : (running ? "运行中" : installed ? "已停止" : "未安装");
            using (Font f = Theme.FB(14.5f))
                Theme.Str(g, stateText, f, Theme.Text, new RectangleF(62, 120, 230, 30), StringAlignment.Near, StringAlignment.Center);

            Ui.StatusPill(g, new RectangleF(card.Right - 92, 124, 74, 23),
                running ? "正常" : installed ? "未运行" : "未安装", running);

            using (Font f = Theme.F(8.4f))
            {
                string meta = installed
                    ? "farm-ui · " + (status.StartType == "auto" ? "自动启动" : status.StartType == "manual" ? "手动启动" : "启动类型未知")
                    : "当前以命令行方式运行";
                Theme.Str(g, meta, f, Theme.Muted, new RectangleF(38, 156, w - 90, 18));
                using (Font mf = Theme.Mono(8.4f))
                    Theme.TextMono(g, AppConfig.Url, mf, Theme.Text2, new RectangleF(38, 176, w - 90, 18));
            }

            if (status != null && !string.IsNullOrEmpty(status.Detail) && !busy)
            {
                using (Font f = Theme.F(7.8f))
                    Theme.Str(g, status.Detail, f, Theme.Err, new RectangleF(38, 204, w - 90, 18));
            }
            else if (notice.Length > 0 && DateTime.Now < noticeUntil)
            {
                using (Font f = Theme.F(7.8f))
                    Theme.Str(g, notice, f, noticeOk ? Theme.Ok : Theme.Err, new RectangleF(38, 204, w - 90, 18));
            }

            // 打开控制台
            btnOpen.Paint(g);

            // 启停按钮
            btnStart.Paint(g);
            btnStop.Paint(g);
            btnRestart.Paint(g);

            // 开关卡片
            RectangleF pref = new RectangleF(22, 366, w - 44, 126);
            Theme.Shadow(g, pref, 16);
            Theme.DrawRound(g, pref, 16, Theme.Card, Theme.Border, 1f);
            tgAuto.Paint(g);
            using (Pen p = new Pen(Theme.Border, 1f))
                g.DrawLine(p, 34, 426, w - 34, 426);
            tgTray.Paint(g);

            // 密码卡片
            RectangleF pw = new RectangleF(22, 506, w - 44, 92);
            Theme.Shadow(g, pw, 16);
            Theme.DrawRound(g, pw, 16, Theme.Card, Theme.Border, 1f);
            using (Font f = Theme.FB(7.6f))
                Theme.Str(g, "登录密码", f, Theme.Faint, new RectangleF(38, 518, 200, 16));
            string pass = AppConfig.ReadPassword();
            string shown = pass.Length == 0 ? "未生成（服务未安装）" : (revealed ? pass : "••••••••••••");
            using (Font f = Theme.Mono(9.2f))
                Theme.TextMono(g, shown, f, pass.Length == 0 ? Theme.Faint : Theme.Text2,
                    new RectangleF(38, 538, w - 230, 20));
            btnReveal.Enabled = pass.Length > 0;
            btnCopy.Enabled = pass.Length > 0;
            btnReveal.Paint(g);
            btnCopy.Paint(g);

            // 页脚
            using (Font f = Theme.F(7.6f))
                Theme.Str(g, "farm " + AppConfig.Version + " · 本机 " + Environment.MachineName, f, Theme.Faint,
                    new RectangleF(22, H - 58, w - 44, 16));
            lnkLog.Paint(g);
            lnkUninstall.Paint(g);
        }

        protected override void OnMouseMove(MouseEventArgs e)
        {
            base.OnMouseMove(e);
            Point lp = LogicalPoint(e.Location);
            bool changed = false;
            bool hand = false;
            foreach (ButtonSpec b in buttons)
            {
                bool h = b.Contains(lp);
                if (h) hand = true;
                if (b.Hover != h) { b.Hover = h; changed = true; }
            }
            foreach (ToggleSpec t in toggles)
            {
                bool h = t.Contains(lp);
                if (h) hand = true;
                if (t.Hover != h) { t.Hover = h; changed = true; }
            }
            foreach (LinkSpec l in links)
            {
                bool h = l.Contains(lp);
                if (h) hand = true;
                if (l.Hover != h) { l.Hover = h; changed = true; }
            }
            Ui.SetCursor(this, hand ? Cursors.Hand : Cursors.Default);
            if (changed) Invalidate();
        }

        protected override void OnMouseLeave(EventArgs e)
        {
            base.OnMouseLeave(e);
            foreach (ButtonSpec b in buttons) b.Hover = false;
            foreach (ToggleSpec t in toggles) t.Hover = false;
            foreach (LinkSpec l in links) l.Hover = false;
            Ui.SetCursor(this, Cursors.Default);
            Invalidate();
        }

        protected override void OnMouseDown(MouseEventArgs e)
        {
            base.OnMouseDown(e);
            if (e.Button != MouseButtons.Left) return;
            Point lp = LogicalPoint(e.Location);
            bool onButton = false;
            foreach (ButtonSpec b in buttons)
                if (b.Contains(lp)) { b.Down = true; onButton = true; Invalidate(); }
            if (lp.Y < 76 && !onButton) DragWindow();
        }

        protected override void OnMouseUp(MouseEventArgs e)
        {
            base.OnMouseUp(e);
            if (e.Button != MouseButtons.Left) return;
            Point lp = LogicalPoint(e.Location);
            foreach (ButtonSpec b in buttons)
            {
                bool hit = b.Contains(lp) && b.Down;
                b.Down = false;
                if (hit && b.Click != null) b.Click();
            }
            foreach (ToggleSpec t in toggles)
                if (t.Contains(lp)) t.Click();
            foreach (LinkSpec l in links)
                if (l.Contains(lp) && l.Click != null) l.Click();
            Invalidate();
        }
    }
}





