using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.Drawing;
using System.Threading;
using System.Windows.Forms;
using WinTimer = System.Windows.Forms.Timer;

namespace FarmManager
{
    class TrayContext : ApplicationContext
    {
        readonly NotifyIcon ni;
        readonly WinTimer poll;
        readonly WinTimer showWatch;
        readonly ContextMenuStrip menu;
        readonly ToolStripMenuItem miOpen, miStart, miStop, miRestart, miAuto, miManager, miExit;
        PopoverForm pop;
        ManagerForm manager;
        ServiceApi.Info status;
        Icon lastIcon;
        bool exiting;
        volatile bool showRequested;

        public TrayContext(bool openManager)
        {
            AppConfig.Load();
            status = ServiceApi.Query();

            menu = new ContextMenuStrip();
            miOpen = new ToolStripMenuItem("打开控制台");
            miOpen.Click += delegate { OpenConsole(); };
            miStart = new ToolStripMenuItem("启动服务");
            miStart.Click += delegate { RunService(delegate { ServiceApi.Start(); }); };
            miStop = new ToolStripMenuItem("停止服务");
            miStop.Click += delegate { RunService(delegate { ServiceApi.Stop(); }); };
            miRestart = new ToolStripMenuItem("重启服务");
            miRestart.Click += delegate { RunService(delegate { ServiceApi.Restart(); }); };
            miAuto = new ToolStripMenuItem("开机自启");
            miAuto.Click += delegate { ToggleAuto(); };
            miManager = new ToolStripMenuItem("管理界面");
            miManager.Click += delegate { ShowManager(); };
            miExit = new ToolStripMenuItem("退出托盘");
            miExit.Click += delegate { ExitApp(); };
            menu.Items.Add(miOpen);
            menu.Items.Add(new ToolStripSeparator());
            menu.Items.Add(miStart);
            menu.Items.Add(miStop);
            menu.Items.Add(miRestart);
            menu.Items.Add(new ToolStripSeparator());
            menu.Items.Add(miAuto);
            menu.Items.Add(new ToolStripSeparator());
            menu.Items.Add(miManager);
            menu.Items.Add(miExit);
            menu.Opening += delegate { SyncMenu(); };

            lastIcon = Ui.TrayIcon(status.Running);
            ni = new NotifyIcon();
            ni.Icon = lastIcon;
            ni.Text = Tooltip();
            ni.Visible = true;
            ni.ContextMenuStrip = menu;
            ni.MouseClick += delegate(object s, MouseEventArgs e)
            {
                if (e.Button == MouseButtons.Left) TogglePopover();
            };
            ni.MouseDoubleClick += delegate(object s, MouseEventArgs e)
            {
                if (e.Button == MouseButtons.Left) ShowManager();
            };

            poll = new WinTimer();
            poll.Interval = 3000;
            poll.Tick += delegate { RefreshStatus(); };
            poll.Start();

            showWatch = new WinTimer();
            showWatch.Interval = 200;
            showWatch.Tick += delegate
            {
                if (!showRequested) return;
                showRequested = false;
                ShowManager();
            };
            showWatch.Start();

            if (Program.ShowEvent != null)
            {
                Thread w = new Thread(delegate()
                {
                    while (true)
                    {
                        try
                        {
                            Program.ShowEvent.WaitOne();
                            showRequested = true;
                        }
                        catch { break; }
                    }
                });
                w.IsBackground = true;
                w.Start();
            }

            if (openManager) ShowManager();
        }

        string Tooltip()
        {
            string s = status == null ? "未安装" : status.Running ? "运行中" : status.Installed ? "已停止" : "未安装";
            string t = "全端总控 · " + s;
            if (t.Length > 62) t = t.Substring(0, 62);
            return t;
        }

        public void RefreshStatus()
        {
            ServiceApi.Info old = status;
            status = ServiceApi.Query();
            bool changed = old == null || old.Running != status.Running || old.Installed != status.Installed;
            if (changed)
            {
                Icon icon = Ui.TrayIcon(status.Running);
                ni.Icon = icon;
                if (lastIcon != null && lastIcon != icon) lastIcon.Dispose();
                lastIcon = icon;
                ni.Text = Tooltip();
            }
            if (pop != null && pop.Visible) pop.Reload();
            if (manager != null && manager.Visible) manager.Reload();
        }

        void SyncMenu()
        {
            bool installed = status != null && status.Installed;
            bool running = status != null && status.Running;
            miOpen.Enabled = running;
            miStart.Enabled = installed && !running;
            miStop.Enabled = installed && running;
            miRestart.Enabled = installed && running;
            miAuto.Enabled = installed;
            miAuto.Checked = installed && status.StartType == "auto";
        }

        void RunService(Action action)
        {
            Thread t = new Thread(delegate()
            {
                try { action(); }
                catch (Exception ex)
                {
                    MessageBox.Show(ex.Message, "全端总控", MessageBoxButtons.OK, MessageBoxIcon.Warning);
                }
                RefreshStatus();
            });
            t.IsBackground = true;
            t.Start();
        }

        void ToggleAuto()
        {
            if (status == null || !status.Installed) return;
            bool on = status.StartType != "auto";
            Thread t = new Thread(delegate()
            {
                try { ServiceApi.SetAuto(on); }
                catch (Exception ex)
                {
                    MessageBox.Show(ex.Message, "全端总控", MessageBoxButtons.OK, MessageBoxIcon.Warning);
                }
                RefreshStatus();
            });
            t.IsBackground = true;
            t.Start();
        }

        public void OpenConsole()
        {
            if (status == null || !status.Running)
            {
                MessageBox.Show("服务还没启动。先点「启动服务」。", "全端总控",
                    MessageBoxButtons.OK, MessageBoxIcon.Information);
                return;
            }
            try { Process.Start(new ProcessStartInfo(AppConfig.LoginUrl) { UseShellExecute = true }); }
            catch { }
        }

        public void ShowManager()
        {
            HidePopover();
            if (manager == null || manager.IsDisposed)
            {
                manager = new ManagerForm(this);
                manager.FormClosed += delegate { manager = null; };
            }
            manager.Show();
            if (manager.WindowState == FormWindowState.Minimized) manager.WindowState = FormWindowState.Normal;
            manager.Activate();
        }

        public void TogglePopover()
        {
            if (pop != null && pop.Visible) { HidePopover(); return; }
            ShowPopover();
        }

        void ShowPopover()
        {
            if (pop == null || pop.IsDisposed) pop = new PopoverForm(this);
            pop.Reload();
            pop.ShowAtTray();
        }

        public void ShowPopoverPreview() { ShowPopover(); }

        public void HidePopover()
        {
            if (pop != null && pop.Visible) pop.Hide();
        }

        public void ExitApp()
        {
            exiting = true;
            poll.Stop();
            showWatch.Stop();
            ni.Visible = false;
            ni.Dispose();
            if (pop != null) pop.Dispose();
            if (manager != null) manager.Dispose();
            ExitThread();
        }

        protected override void Dispose(bool disposing)
        {
            if (disposing && !exiting)
            {
                if (ni != null) ni.Dispose();
                if (lastIcon != null) lastIcon.Dispose();
                if (poll != null) poll.Dispose();
            }
            base.Dispose(disposing);
        }
    }

    class PopoverForm : RoundedForm
    {
        readonly TrayContext tray;
        readonly List<ButtonSpec> buttons = new List<ButtonSpec>();
        readonly List<ToggleSpec> toggles = new List<ToggleSpec>();
        readonly List<LinkSpec> links = new List<LinkSpec>();
        ButtonSpec btnOpen, btnStart, btnStop, btnRestart;
        ToggleSpec tgAuto, tgTray;
        LinkSpec lnkManager, lnkExit;
        ServiceApi.Info status;
        bool busy;
        readonly WinTimer anim;
        int step;
        int targetY;

        public PopoverForm(TrayContext tray)
        {
            this.tray = tray;
            Text = "全端总控 · 托盘";
            SetLogicalSize(360, 400);
            Radius = 20f;
            ShowInTaskbar = false;
            TopMost = true;
            StartPosition = FormStartPosition.Manual;
            Deactivate += delegate { Hide(); };
            KeyPreview = true;
            Build();
            anim = new WinTimer();
            anim.Interval = 16;
            anim.Tick += delegate
            {
                step++;
                double v = Math.Min(1.0, step / 10.0);
                Opacity = v;
                Location = new Point(Location.X, (int)(targetY + (1 - v) * 10));
                if (v >= 1.0) anim.Stop();
            };
        }

        void Build()
        {
            float w = W;

            btnOpen = new ButtonSpec();
            btnOpen.Rect = new RectangleF(18, 112, w - 36, 40);
            btnOpen.Text = "打开控制台";
            btnOpen.Kind = "primary";
            btnOpen.Click = delegate { tray.OpenConsole(); };
            buttons.Add(btnOpen);

            float gap = 8;
            float bw = (w - 36 - gap * 2) / 3f;
            btnStart = new ButtonSpec();
            btnStart.Rect = new RectangleF(18, 162, bw, 34);
            btnStart.Text = "启动";
            btnStart.Click = delegate { DoBusy(delegate { ServiceApi.Start(); }); };
            buttons.Add(btnStart);

            btnStop = new ButtonSpec();
            btnStop.Rect = new RectangleF(18 + bw + gap, 162, bw, 34);
            btnStop.Text = "停止";
            btnStop.Click = delegate { DoBusy(delegate { ServiceApi.Stop(); }); };
            buttons.Add(btnStop);

            btnRestart = new ButtonSpec();
            btnRestart.Rect = new RectangleF(18 + (bw + gap) * 2, 162, bw, 34);
            btnRestart.Text = "重启";
            btnRestart.Click = delegate { DoBusy(delegate { ServiceApi.Restart(); }); };
            buttons.Add(btnRestart);

            tgAuto = new ToggleSpec();
            tgAuto.Rect = new RectangleF(18, 216, w - 36, 46);
            tgAuto.Title = "开机自启";
            tgAuto.Desc = "系统启动时自动拉起服务";
            tgAuto.Changed = delegate(bool on) { DoToggleAuto(on); };
            toggles.Add(tgAuto);

            tgTray = new ToggleSpec();
            tgTray.Rect = new RectangleF(18, 268, w - 36, 46);
            tgTray.Title = "登录时启动托盘";
            tgTray.Desc = "登录 Windows 后驻留托盘";
            tgTray.Changed = delegate(bool on)
            {
                try { AppConfig.SetTrayAutoStart(on); }
                catch (Exception ex) { MessageBox.Show(ex.Message, "全端总控"); }
                Invalidate();
            };
            toggles.Add(tgTray);

            lnkManager = new LinkSpec();
            lnkManager.Rect = new RectangleF(18, H - 40, 100, 24);
            lnkManager.Text = "管理界面";
            lnkManager.Click = delegate { tray.ShowManager(); };
            links.Add(lnkManager);

            lnkExit = new LinkSpec();
            lnkExit.Rect = new RectangleF(w - 88, H - 40, 70, 24);
            lnkExit.Text = "退出托盘";
            lnkExit.Color = Theme.Muted;
            lnkExit.Click = delegate { tray.ExitApp(); };
            links.Add(lnkExit);
        }

        public void ShowAtTray()
        {
            Rectangle wa = Screen.FromPoint(Cursor.Position).WorkingArea;
            int x = wa.Right - Width - 12;
            targetY = wa.Bottom - Height - 12;
            Location = new Point(x, targetY + 10);
            Opacity = 0;
            step = 0;
            Show();
            BringToFront();
            Activate();
            anim.Start();
        }

        public void Reload()
        {
            status = ServiceApi.Query();
            tgAuto.Checked = status.StartType == "auto";
            tgAuto.Enabled = status.Installed && !busy;
            tgTray.Checked = AppConfig.TrayAutoStart();
            btnOpen.Enabled = status.Running;
            btnOpen.Kind = status.Running ? "primary" : "secondary";
            btnStart.Enabled = status.Installed && !status.Running && !busy;
            btnStop.Enabled = status.Installed && status.Running && !busy;
            btnRestart.Enabled = status.Installed && status.Running && !busy;
            Invalidate();
        }

        void DoBusy(Action action)
        {
            if (busy) return;
            busy = true;
            Reload();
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
                        Reload();
                        if (err != null) MessageBox.Show(err, "全端总控", MessageBoxButtons.OK, MessageBoxIcon.Warning);
                    }));
                }
                catch { }
            });
            t.IsBackground = true;
            t.Start();
        }

        void DoToggleAuto(bool on)
        {
            Thread t = new Thread(delegate()
            {
                try { ServiceApi.SetAuto(on); }
                catch (Exception ex)
                {
                    MessageBox.Show(ex.Message, "全端总控", MessageBoxButtons.OK, MessageBoxIcon.Warning);
                }
                try { BeginInvoke(new Action(delegate() { Reload(); })); } catch { }
            });
            t.IsBackground = true;
            t.Start();
        }

        protected override void OnPaint(PaintEventArgs e)
        {
            Graphics g = Theme.Prepare(e.Graphics);
            g.ScaleTransform(UiScale, UiScale);
            g.Clear(Theme.Bg);

            float w = W;
            Ui.Logo(g, new RectangleF(18, 16, 30, 30));
            using (Font f = Theme.FB(11.5f))
                Theme.Str(g, "全端总控", f, Theme.Text, new RectangleF(56, 14, 190, 20));
            using (Font f = Theme.FB(6.6f))
                Theme.Str(g, "FARM CONSOLE", f, Theme.Faint, new RectangleF(57, 33, 180, 12));

            bool running = status != null && status.Running;
            bool installed = status != null && status.Installed;
            Ui.StatusPill(g, new RectangleF(w - 86, 18, 68, 22),
                running ? "运行中" : installed ? "已停止" : "未安装", running);

            string state = busy ? "处理中…" : running ? "运行中" : installed ? "已停止" : "未安装";
            using (Font f = Theme.FB(19f))
                Theme.Str(g, state, f, Theme.Text, new RectangleF(18, 58, w - 36, 28));
            using (Font f = Theme.F(8.2f))
                Theme.Str(g, installed ? "farm-ui · " + AppConfig.Url : "先安装桌面端以注册服务", f, Theme.Muted,
                    new RectangleF(18, 86, w - 36, 18));

            btnOpen.Paint(g);
            btnStart.Paint(g);
            btnStop.Paint(g);
            btnRestart.Paint(g);

            using (Pen p = new Pen(Theme.Border, 1f))
                g.DrawLine(p, 18, 204, w - 18, 204);

            tgAuto.Paint(g);
            tgTray.Paint(g);

            using (Font f = Theme.F(7.4f))
                Theme.Str(g, "右键托盘图标可快速启停", f, Theme.Faint,
                    new RectangleF(18, H - 64, w - 36, 18));
            lnkManager.Paint(g);
            lnkExit.Paint(g);
        }

        protected override void OnKeyDown(KeyEventArgs e)
        {
            base.OnKeyDown(e);
            if (e.KeyCode == Keys.Escape) Hide();
        }

        protected override void OnMouseMove(MouseEventArgs e)
        {
            base.OnMouseMove(e);
            Point lp = LogicalPoint(e.Location);
            bool changed = false, hand = false;
            foreach (ButtonSpec b in buttons) { bool h = b.Contains(lp); if (h) hand = true; if (b.Hover != h) { b.Hover = h; changed = true; } }
            foreach (ToggleSpec t in toggles) { bool h = t.Contains(lp); if (h) hand = true; if (t.Hover != h) { t.Hover = h; changed = true; } }
            foreach (LinkSpec l in links) { bool h = l.Contains(lp); if (h) hand = true; if (l.Hover != h) { l.Hover = h; changed = true; } }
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
            foreach (ButtonSpec b in buttons) { if (b.Contains(lp)) { b.Down = true; onButton = true; } }
            if (lp.Y < 50 && !onButton) DragWindow();
            Invalidate();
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
            foreach (ToggleSpec t in toggles) if (t.Contains(lp)) t.Click();
            foreach (LinkSpec l in links) if (l.Contains(lp) && l.Click != null) l.Click();
            Invalidate();
        }
    }
}






