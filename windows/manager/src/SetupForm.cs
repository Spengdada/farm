using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.Drawing;
using System.IO;
using System.Threading;
using System.Windows.Forms;
using Microsoft.Win32;
using WinTimer = System.Windows.Forms.Timer;

namespace FarmManager
{
    class CheckSpec
    {
        public RectangleF Rect;
        public string Title = "";
        public string Desc = "";
        public bool Checked;
        public bool Hover;
        public Action<bool> Changed;

        public bool Contains(Point p) { return Rect.Contains(p); }

        public void Paint(Graphics g)
        {
            RectangleF box = new RectangleF(Rect.X, Rect.Y + (Rect.Height - 20) / 2, 20, 20);
            if (Checked)
            {
                Theme.FillRound(g, box, 6, Theme.Accent);
                using (Pen p = new Pen(Color.White, 2f))
                {
                    p.StartCap = System.Drawing.Drawing2D.LineCap.Round;
                    p.EndCap = System.Drawing.Drawing2D.LineCap.Round;
                    g.DrawLines(p, new PointF[] {
                        new PointF(box.X + 5, box.Y + 10),
                        new PointF(box.X + 8.5f, box.Y + 14),
                        new PointF(box.X + 15, box.Y + 6.5f)
                    });
                }
            }
            else
            {
                Theme.DrawRound(g, box, 6, Theme.Card, Hover ? Theme.Accent : Theme.Border, 1.2f);
            }
            using (Font f = Theme.FB(9.0f))
                Theme.Str(g, Title, f, Theme.Text, new RectangleF(Rect.X + 30, Rect.Y + 1, Rect.Width - 30, 18));
            if (!string.IsNullOrEmpty(Desc))
            {
                using (Font f = Theme.F(7.8f))
                    Theme.Str(g, Desc, f, Theme.Muted, new RectangleF(Rect.X + 30, Rect.Y + 18, Rect.Width - 30, 16));
            }
        }

        public void Click()
        {
            Checked = !Checked;
            if (Changed != null) Changed(Checked);
        }
    }

    class SetupForm : RoundedForm
    {
        readonly bool uninstallMode;
        readonly List<ButtonSpec> buttons = new List<ButtonSpec>();
        readonly List<CheckSpec> checks = new List<CheckSpec>();
        readonly TextBox tbDir = new TextBox();
        readonly TextBox tbPort = new TextBox();
        ButtonSpec btnInstall, btnCancel, btnBrowse, btnOpenManager, btnDone, btnUninstall;
        CheckSpec ckAuto, ckTray, ckDesktop, ckKeep;
        int page = 1;
        int progress;
        string stepText = "";
        string errorText = "";
        bool finished;
        bool busy;
        readonly WinTimer spin;
        int spinAngle;

        public SetupForm(bool uninstall)
        {
            uninstallMode = uninstall;
            SetLogicalSize(760, 560);
            Radius = 22f;
            ShowInTaskbar = true;
            Text = uninstall ? "卸载全端总控" : "安装全端总控";
            Icon = Ui.LoadAppIcon();
            Build();
            if (uninstallMode)
            {
                page = 1;
                ckKeep.Checked = true;
                btnInstall.Visible = false;
                btnUninstall.Visible = true;
                btnOpenManager.Visible = false;
                btnDone.Visible = false;
            }
            SetPage(1);
            spin = new WinTimer();
            spin.Interval = 40;
            spin.Tick += delegate { spinAngle = (spinAngle + 12) % 360; if (page == 2) Invalidate(); };
            spin.Start();
        }

        void Build()
        {
            float w = W;

            btnCancel = new ButtonSpec();
            btnCancel.Rect = new RectangleF(w - 220, 500, 96, 38);
            btnCancel.Text = "取消";
            btnCancel.Click = delegate { Close(); };
            buttons.Add(btnCancel);

            btnInstall = new ButtonSpec();
            btnInstall.Rect = new RectangleF(w - 116, 500, 80, 38);
            btnInstall.Text = "安装";
            btnInstall.Kind = "primary";
            btnInstall.Click = delegate { StartInstall(); };
            buttons.Add(btnInstall);

            btnUninstall = new ButtonSpec();
            btnUninstall.Rect = new RectangleF(w - 130, 500, 94, 38);
            btnUninstall.Text = "卸载";
            btnUninstall.Kind = "danger";
            btnUninstall.Visible = false;
            btnUninstall.Click = delegate { StartUninstall(); };
            buttons.Add(btnUninstall);

            btnBrowse = new ButtonSpec();
            btnBrowse.Rect = new RectangleF(w - 150, 184, 96, 32);
            btnBrowse.Text = "浏览…";
            btnBrowse.Click = delegate { BrowseDir(); };
            buttons.Add(btnBrowse);

            btnOpenManager = new ButtonSpec();
            btnOpenManager.Rect = new RectangleF(w / 2f - 150, 402, 140, 40);
            btnOpenManager.Text = "打开管理界面";
            btnOpenManager.Kind = "primary";
            btnOpenManager.Click = delegate { OpenManager(); };
            buttons.Add(btnOpenManager);

            btnDone = new ButtonSpec();
            btnDone.Rect = uninstallMode
                ? new RectangleF(w / 2f - 70, 402, 140, 40)
                : new RectangleF(w / 2f + 2, 402, 140, 40);
            btnDone.Text = "完成";
            btnDone.Click = delegate { Close(); };
            buttons.Add(btnDone);

            ckAuto = new CheckSpec();
            ckAuto.Rect = new RectangleF(40, 348, 400, 30);
            ckAuto.Title = "开机自启";
            ckAuto.Desc = "把控制台服务设为自动启动";
            ckAuto.Checked = true;
            checks.Add(ckAuto);

            ckTray = new CheckSpec();
            ckTray.Rect = new RectangleF(40, 382, 400, 30);
            ckTray.Title = "登录时启动托盘";
            ckTray.Desc = "登录 Windows 后在托盘显示全端总控";
            ckTray.Checked = true;
            checks.Add(ckTray);

            ckDesktop = new CheckSpec();
            ckDesktop.Rect = new RectangleF(40, 416, 400, 30);
            ckDesktop.Title = "创建桌面快捷方式";
            ckDesktop.Checked = true;
            checks.Add(ckDesktop);

            ckKeep = new CheckSpec();
            ckKeep.Rect = new RectangleF(40, 300, 520, 30);
            ckKeep.Title = "保留配置与登录密码";
            ckKeep.Desc = "下次安装可继续使用原来的 hub 连接";
            checks.Add(ckKeep);

            SetupInputs();
        }

        int S(float v) { return (int)Math.Round(v * UiScale); }

        void SetupInputs()
        {            tbDir.BorderStyle = BorderStyle.None;
            tbDir.BackColor = Theme.Inset;
            tbDir.ForeColor = Theme.Text;
            tbDir.Font = Theme.F(9.2f);
            tbDir.SetBounds(S(56), S(190), S(530), S(24));
            tbDir.Text = DefaultInstallDir();
            Controls.Add(tbDir);

            tbPort.BorderStyle = BorderStyle.None;
            tbPort.BackColor = Theme.Inset;
            tbPort.ForeColor = Theme.Text;
            tbPort.Font = Theme.F(9.2f);
            tbPort.SetBounds(S(56), S(284), S(100), S(24));
            tbPort.Text = "8787";
            Controls.Add(tbPort);
        }

        string DefaultInstallDir()
        {
            try
            {
                using (RegistryKey k = Registry.LocalMachine.OpenSubKey(SetupEngine.UninstallKey))
                {
                    if (k != null)
                    {
                        object v = k.GetValue("InstallLocation");
                        if (v is string && ((string)v).Length > 0) return (string)v;
                    }
                }
            }
            catch { }
            return @"C:\Program Files\farm-console";
        }

        void BrowseDir()
        {
            using (FolderBrowserDialog d = new FolderBrowserDialog())
            {
                d.Description = "选择安装目录";
                d.ShowNewFolderButton = true;
                if (Directory.Exists(tbDir.Text)) d.SelectedPath = tbDir.Text;
                if (d.ShowDialog(this) == DialogResult.OK) tbDir.Text = d.SelectedPath;
            }
        }

        void StartInstall()
        {
            if (busy) return;
            string dir = tbDir.Text.Trim();
            int port;
            if (!Path.IsPathRooted(dir)) { MessageBox.Show("安装目录必须是绝对路径。", "全端总控"); return; }
            if (!int.TryParse(tbPort.Text.Trim(), out port) || port < 1 || port > 65535)
            {
                MessageBox.Show("端口必须在 1–65535 之间。", "全端总控");
                return;
            }
            if (!ServiceApi.Query().Installed && SetupEngine.PortInUse(port))
            {
                MessageBox.Show("端口 " + port + " 已被占用。先关闭占用它的程序，或换一个端口。", "全端总控");
                return;
            }
            if (!SetupEngine.IsAdmin())
            {
                MessageBox.Show("安装需要管理员权限。请右键以管理员身份运行安装包。", "全端总控");
                return;
            }

            InstallOptions opt = new InstallOptions();
            opt.Dir = Path.GetFullPath(dir);
            opt.Port = port;
            opt.ServiceAuto = ckAuto.Checked;
            opt.TrayAuto = ckTray.Checked;
            opt.DesktopShortcut = ckDesktop.Checked;

            busy = true;
            errorText = "";
            SetPage(2);
            progress = 0;
            stepText = "准备安装…";
            Invalidate();

            Thread t = new Thread(delegate()
            {
                try
                {
                    SetupEngine.Install(opt, delegate(int p, string s) { PostProgress(p, s); });
                    PostDone();
                }
                catch (Exception ex) { PostFail(ex.Message); }
            });
            t.IsBackground = true;
            t.Start();
        }

        void StartUninstall()
        {
            if (busy) return;
            string dir = DefaultInstallDir();
            if (!Directory.Exists(dir))
            {
                MessageBox.Show("找不到安装目录：" + dir, "全端总控");
                return;
            }
            if (MessageBox.Show("确定卸载全端总控？\n\n服务会停止，快捷方式和开机启动会被移除。",
                "卸载确认", MessageBoxButtons.OKCancel, MessageBoxIcon.Warning) != DialogResult.OK) return;

            busy = true;
            errorText = "";
            SetPage(2);
            progress = 0;
            stepText = "准备卸载…";
            Invalidate();

            bool keep = ckKeep.Checked;
            Thread t = new Thread(delegate()
            {
                try
                {
                    SetupEngine.Uninstall(dir, keep, delegate(int p, string s) { PostProgress(p, s); });
                    PostDone();
                }
                catch (Exception ex) { PostFail(ex.Message); }
            });
            t.IsBackground = true;
            t.Start();
        }

        void PostProgress(int p, string s)
        {
            try
            {
                BeginInvoke(new Action(delegate()
                {
                    progress = p;
                    stepText = s;
                    Invalidate();
                }));
            }
            catch { }
        }

        void PostDone()
        {
            try
            {
                BeginInvoke(new Action(delegate()
                {
                    busy = false;
                    finished = true;
                    SetPage(3);
                    progress = 100;
                    Invalidate();
                }));
            }
            catch { }
        }

        void PostFail(string msg)
        {
            try
            {
                BeginInvoke(new Action(delegate()
                {
                    busy = false;
                    SetPage(1);
                    errorText = msg;
                    Invalidate();
                    MessageBox.Show(msg, "全端总控", MessageBoxButtons.OK, MessageBoxIcon.Error);
                }));
            }
            catch { }
        }

        void SetPage(int p)
        {
            page = p;
            bool p1 = p == 1;
            bool p3 = p == 3;
            btnCancel.Visible = p1;
            btnInstall.Visible = p1 && !uninstallMode;
            btnUninstall.Visible = p1 && uninstallMode;
            btnBrowse.Visible = p1 && !uninstallMode;
            btnOpenManager.Visible = p3 && !uninstallMode;
            btnDone.Visible = p3;
            SetInputsVisible(p1 && !uninstallMode);
        }

        void SetInputsVisible(bool on)
        {
            tbDir.Visible = on;
            tbPort.Visible = on;
        }

        void OpenManager()
        {
            try
            {
                string exe = Path.Combine(DefaultInstallDir(), "FarmManager.exe");
                if (File.Exists(exe))
                    Process.Start(new ProcessStartInfo("explorer.exe", "\"" + exe + "\"") { UseShellExecute = true });
            }
            catch { }
            Close();
        }

        protected override void OnPaint(PaintEventArgs e)
        {
            Graphics g = Theme.Prepare(e.Graphics);
            g.ScaleTransform(UiScale, UiScale);
            g.Clear(Theme.Bg);
            float w = W;

            if (page == 2)
            {
                PaintProgress(g, w);
                return;
            }
            if (finished)
            {
                PaintDone(g, w);
                return;
            }
            if (uninstallMode)
            {
                PaintUninstall(g, w);
                return;
            }
            PaintInstall(g, w);
        }

        void PaintHeader(Graphics g, string title, string sub)
        {
            Ui.Logo(g, new RectangleF(38, 32, 48, 48));
            using (Font f = Theme.FB(21f))
                Theme.Str(g, title, f, Theme.Text, new RectangleF(102, 30, 600, 30));
            using (Font f = Theme.F(8.6f))
                Theme.Str(g, sub, f, Theme.Muted, new RectangleF(103, 63, 600, 18));
        }

        void PaintInstall(Graphics g, float w)
        {
            PaintHeader(g, "安装全端总控", "把本机控制台注册为系统服务，并在托盘常驻。");
            using (Font f = Theme.F(8.8f))
                Theme.TextWrap(g, "安装后浏览器打开控制台地址即可管理全部设备。控制台只监听 127.0.0.1，登录需要访问密码；服务由 Windows 托管，关掉浏览器不影响后台运行。",
                    f, Theme.Muted, new RectangleF(38, 102, w - 76, 44));

            // 安装位置
            RectangleF c1 = new RectangleF(38, 158, w - 76, 82);
            Theme.DrawRound(g, c1, 14, Theme.Card, Theme.Border, 1f);
            using (Font f = Theme.FB(7.4f))
                Theme.Str(g, "安装位置", f, Theme.Faint, new RectangleF(54, 170, 200, 16));
            Theme.FillRound(g, new RectangleF(54, 186, 540, 34), 9, Theme.Inset);
            btnBrowse.Paint(g);

            // 端口
            RectangleF c2 = new RectangleF(38, 252, w - 76, 82);
            Theme.DrawRound(g, c2, 14, Theme.Card, Theme.Border, 1f);
            using (Font f = Theme.FB(7.4f))
                Theme.Str(g, "控制台端口", f, Theme.Faint, new RectangleF(54, 264, 200, 16));
            Theme.FillRound(g, new RectangleF(54, 280, 110, 32), 9, Theme.Inset);
            using (Font f = Theme.F(8.0f))
                Theme.Str(g, "默认 8787；被占用时换一个空闲端口", f, Theme.Muted, new RectangleF(178, 280, 480, 32));

            ckAuto.Paint(g);
            ckTray.Paint(g);
            ckDesktop.Paint(g);

            using (Font f = Theme.F(7.6f))
                Theme.Str(g, "安装内容：farm.exe · 控制台服务 · 托盘管理器 · 卸载程序", f, Theme.Faint,
                    new RectangleF(40, 462, w - 80, 18));

            using (Font f = Theme.F(7.4f))
            Theme.Str(g, "farm 1.0.1 · 需要管理员权限", f, Theme.Faint, new RectangleF(38, 510, 240, 18));
            if (errorText.Length > 0)
            {
                using (Font f = Theme.F(8.0f))
                    Theme.Str(g, errorText, f, Theme.Err, new RectangleF(38, 480, w - 260, 18));
            }
            btnCancel.Paint(g);
            btnInstall.Paint(g);
        }

        void PaintUninstall(Graphics g, float w)
        {
            PaintHeader(g, "卸载全端总控", "停止控制台服务，移除快捷方式和开机启动。");
            using (Font f = Theme.F(8.8f))
                Theme.TextWrap(g, "程序文件会被删除；如果你的配置还在使用，建议保留配置与登录密码，下次安装可以直接接上原来的 hub。",
                    f, Theme.Muted, new RectangleF(38, 110, w - 76, 50));
            ckKeep.Paint(g);
            string dir = DefaultInstallDir();
            using (Font f = Theme.F(7.6f))
                Theme.Str(g, "安装目录：" + dir, f, Theme.Faint, new RectangleF(40, 350, w - 80, 18));
            using (Font f = Theme.F(7.6f))
            Theme.Str(g, "farm 1.0.1", f, Theme.Faint, new RectangleF(38, 510, 240, 18));
            btnCancel.Paint(g);
            btnUninstall.Paint(g);
        }

        void PaintProgress(Graphics g, float w)
        {
            PaintHeader(g, uninstallMode ? "正在卸载" : "正在安装", stepText);
            RectangleF card = new RectangleF(38, 116, w - 76, 132);
            Theme.DrawRound(g, card, 16, Theme.Card, Theme.Border, 1f);
            using (Font f = Theme.FB(9.4f))
                Theme.Str(g, stepText, f, Theme.Text, new RectangleF(58, 138, w - 116, 20));
            Theme.FillRound(g, new RectangleF(58, 174, w - 116, 8), 4, Theme.Inset);
            if (progress > 0)
                Theme.FillRound(g, new RectangleF(58, 174, (w - 116) * Math.Max(2, progress) / 100f, 8), 4, Theme.Accent);
            using (Font f = Theme.FB(15f))
                Theme.Str(g, progress + "%", f, Theme.Text, new RectangleF(58, 198, 120, 26));
            using (Font f = Theme.F(7.8f))
                Theme.Str(g, "请稍候，安装期间不要关闭窗口。", f, Theme.Muted, new RectangleF(58, 228, w - 116, 18));

            // 旋转小弧
            float cx = w - 86, cy = 152, rad = 14;
            using (Pen p = new Pen(Theme.Accent, 3f))
            {
                p.StartCap = System.Drawing.Drawing2D.LineCap.Round;
                p.EndCap = System.Drawing.Drawing2D.LineCap.Round;
                g.DrawArc(p, cx - rad, cy - rad, rad * 2, rad * 2, spinAngle, 100);
            }
        }

        void PaintDone(Graphics g, float w)
        {
            using (SolidBrush b = new SolidBrush(Theme.OkSoft))
                g.FillEllipse(b, w / 2f - 34, 78, 68, 68);
            using (Pen p = new Pen(Theme.Ok, 3.2f))
            {
                p.StartCap = System.Drawing.Drawing2D.LineCap.Round;
                p.EndCap = System.Drawing.Drawing2D.LineCap.Round;
                g.DrawLines(p, new PointF[] {
                    new PointF(w / 2f - 14, 112),
                    new PointF(w / 2f - 3, 123),
                    new PointF(w / 2f + 16, 101)
                });
            }
            using (Font f = Theme.FB(22f))
                Theme.Str(g, uninstallMode ? "卸载完成" : "安装完成", f, Theme.Text,
                    new RectangleF(38, 164, w - 76, 34), StringAlignment.Center);
            using (Font f = Theme.F(9.0f))
                Theme.Str(g, uninstallMode ? "服务和快捷方式已经移除。" : "控制台已经作为系统服务运行。",
                    f, Theme.Muted, new RectangleF(38, 202, w - 76, 22), StringAlignment.Center);

            if (!uninstallMode)
            {
                RectangleF card = new RectangleF(w / 2f - 210, 244, 420, 76);
                Theme.DrawRound(g, card, 14, Theme.Card, Theme.Border, 1f);
                using (Font f = Theme.FB(7.4f))
                    Theme.Str(g, "控制台地址", f, Theme.Faint, new RectangleF(card.X + 18, card.Y + 12, 380, 16));
                using (Font f = Theme.Mono(10f))
                    Theme.TextMono(g, AppConfig.Url, f, Theme.Text2, new RectangleF(card.X + 18, card.Y + 34, 380, 24));
                using (Font f = Theme.F(7.8f))
                    Theme.Str(g, "登录密码可在管理器的「登录密码」一栏查看或复制。", f, Theme.Muted,
                        new RectangleF(38, 334, w - 76, 18), StringAlignment.Center);
                btnOpenManager.Paint(g);
                btnDone.Paint(g);
            }
            else
            {
                btnDone.Paint(g);
            }
        }

        protected override void OnFormClosed(FormClosedEventArgs e)
        {
            base.OnFormClosed(e);
            if (uninstallMode && finished)
                SetupEngine.ScheduleSelfDelete(DefaultInstallDir());
        }

        protected override void OnMouseMove(MouseEventArgs e)
        {
            base.OnMouseMove(e);
            Point lp = LogicalPoint(e.Location);
            bool changed = false, hand = false;
            foreach (ButtonSpec b in buttons)
            {
                if (!b.Enabled) continue;
                bool h = b.Contains(lp);
                if (h) hand = true;
                if (b.Hover != h) { b.Hover = h; changed = true; }
            }
            foreach (CheckSpec c in checks)
            {
                if (page != 1 || (uninstallMode && c != ckKeep) || (!uninstallMode && c == ckKeep)) continue;
                bool h = c.Contains(lp);
                if (h) hand = true;
                if (c.Hover != h) { c.Hover = h; changed = true; }
            }
            Ui.SetCursor(this, hand ? Cursors.Hand : Cursors.Default);
            if (changed) Invalidate();
        }

        protected override void OnMouseLeave(EventArgs e)
        {
            base.OnMouseLeave(e);
            foreach (ButtonSpec b in buttons) b.Hover = false;
            foreach (CheckSpec c in checks) c.Hover = false;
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
                if (b.Visible && b.Enabled && b.Contains(lp)) { b.Down = true; onButton = true; Invalidate(); }
            if (lp.Y < 96 && !onButton) DragWindow();
        }

        protected override void OnMouseUp(MouseEventArgs e)
        {
            base.OnMouseUp(e);
            if (e.Button != MouseButtons.Left) return;
            Point lp = LogicalPoint(e.Location);
            foreach (ButtonSpec b in buttons)
            {
                bool hit = b.Visible && b.Enabled && b.Contains(lp) && b.Down;
                b.Down = false;
                if (hit && b.Click != null) b.Click();
            }
            if (page == 1)
            {
                foreach (CheckSpec c in checks)
                {
                    if (!c.Contains(lp)) continue;
                    if (uninstallMode)
                    {
                        if (c == ckKeep) { c.Click(); Invalidate(); }
                    }
                    else
                    {
                        if (c != ckKeep) { c.Click(); Invalidate(); }
                    }
                }
            }
            Invalidate();
        }
    }
}






