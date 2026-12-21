using System;
using System.Drawing;
using System.Drawing.Drawing2D;
using System.Drawing.Imaging;
using System.Reflection;
using System.Windows.Forms;

namespace FarmManager
{
    class ButtonSpec
    {
        public RectangleF Rect;
        public string Text = "";
        public string Kind = "secondary"; // primary / secondary / quiet / danger
        public bool Enabled = true;
        public bool Visible = true;
        public bool Hover;
        public bool Down;
        public Action Click;

        public bool Contains(Point p) { return Visible && Enabled && Rect.Contains(p); }

        public void Paint(Graphics g)
        {
            if (!Visible) return;
            float r = 10f;
            Color fill;
            Color text;
            Color border = Color.Transparent;
            float bw = 0;

            if (Kind == "primary")
            {
                fill = Hover ? Theme.AccentHover : Theme.Accent;
                text = Color.White;
            }
            else if (Kind == "danger")
            {
                fill = Theme.ErrSoft;
                text = Theme.Err;
            }
            else if (Kind == "quiet")
            {
                fill = Hover ? Theme.Inset : Color.Transparent;
                text = Hover ? Theme.Text : Theme.Muted;
            }
            else
            {
                fill = Hover ? Theme.Inset : Theme.Card;
                text = Theme.Text;
                border = Theme.Border;
                bw = 1f;
            }

            if (Down && Enabled)
                fill = ControlPaint.Dark(fill, 0.04f);
            if (!Enabled)
            {
                fill = Theme.Inset;
                text = Theme.Faint;
                border = Color.Transparent;
            }

            if (fill.A > 0)
                Theme.FillRound(g, Rect, r, fill);
            if (bw > 0)
            {
                using (GraphicsPath p = Theme.Round(Rect, r))
                using (Pen pen = new Pen(border, bw))
                    g.DrawPath(pen, p);
            }
            using (Font f = Theme.FB(9.2f))
                Theme.Str(g, Text, f, text, Rect, StringAlignment.Center, StringAlignment.Center);
        }
    }

    class ToggleSpec
    {
        public RectangleF Rect;      // 整行可点
        public string Title = "";
        public string Desc = "";
        public bool Checked;
        public bool Enabled = true;
        public Action<bool> Changed;
        public bool Hover;

        public bool Contains(Point p) { return Enabled && Rect.Contains(p); }

        public RectangleF SwitchRect
        {
            get { return new RectangleF(Rect.Right - 58, Rect.Y + (Rect.Height - 26) / 2, 44, 26); }
        }

        public void Paint(Graphics g)
        {
            RectangleF sw = SwitchRect;
            Color track = Checked ? Theme.Ok : (Hover ? Theme.Border : Theme.Inset);
            if (!Enabled) track = Theme.Inset;
            Theme.FillRound(g, sw, 13f, track);
            float thumbX = Checked ? sw.Right - 23 : sw.X + 3;
            using (SolidBrush b = new SolidBrush(Enabled ? Color.White : Theme.Faint))
                g.FillEllipse(b, thumbX, sw.Y + 3, 20, 20);

            using (Font f1 = Theme.FB(9.4f))
                Theme.Str(g, Title, f1, Enabled ? Theme.Text : Theme.Faint,
                    new RectangleF(Rect.X, Rect.Y + 5, Rect.Width - 66, 20));
            if (!string.IsNullOrEmpty(Desc))
            {
                using (Font f2 = Theme.F(8.0f))
                    Theme.Str(g, Desc, f2, Theme.Muted,
                        new RectangleF(Rect.X, Rect.Y + 24, Rect.Width - 66, 18));
            }
        }

        public void Click()
        {
            if (!Enabled) return;
            Checked = !Checked;
            if (Changed != null) Changed(Checked);
        }
    }

    class LinkSpec
    {
        public RectangleF Rect;
        public string Text = "";
        public Color Color = Theme.Accent;
        public Action Click;
        public bool Hover;

        public bool Contains(Point p) { return Rect.Contains(p); }

        public void Paint(Graphics g)
        {
            using (Font f = Theme.F(8.6f))
                Theme.Str(g, Text, f, Hover ? Theme.AccentHover : Color, Rect, StringAlignment.Near, StringAlignment.Center);
        }
    }

    static class Ui
    {
        public static void Logo(Graphics g, RectangleF r)
        {
            using (GraphicsPath p = Theme.Round(r, r.Width * 0.3f))
            using (LinearGradientBrush b = new LinearGradientBrush(
                new RectangleF(r.X, r.Y, r.Width, r.Height),
                Color.FromArgb(74, 168, 255), Color.FromArgb(0, 87, 184), 135f))
                g.FillPath(b, p);

            float s = r.Width;
            float cx = r.X + s / 2f;
            float cy = r.Y + s / 2f;
            float u = s / 24f;
            using (Pen pen = new Pen(Color.FromArgb(235, 255, 255, 255), 1.9f * u))
            {
                pen.StartCap = LineCap.Round;
                pen.EndCap = LineCap.Round;
                g.DrawLine(pen, cx - 1.4f * u, cy - 6.4f * u, cx - 5.6f * u, cy + 4.6f * u);
                g.DrawLine(pen, cx + 1.4f * u, cy - 6.4f * u, cx + 5.6f * u, cy + 4.6f * u);
                g.DrawLine(pen, cx - 3.6f * u, cy + 5.2f * u, cx + 3.6f * u, cy + 5.2f * u);
            }
            using (SolidBrush b = new SolidBrush(Color.White))
            {
                g.FillEllipse(b, cx - 2.6f * u, cy - 8.4f * u, 5.2f * u, 5.2f * u);
                g.FillEllipse(b, cx - 8.1f * u, cy + 3.2f * u, 5.2f * u, 5.2f * u);
                g.FillEllipse(b, cx + 2.9f * u, cy + 3.2f * u, 5.2f * u, 5.2f * u);
            }
        }

        public static Icon LoadAppIcon()
        {
            try
            {
                using (System.IO.Stream s = Assembly.GetExecutingAssembly().GetManifestResourceStream("farm.ico"))
                {
                    if (s != null) return new Icon(s);
                }
            }
            catch { }
            return SystemIcons.Application;
        }

        public static Icon TrayIcon(bool running)
        {
            Bitmap bmp = new Bitmap(32, 32, PixelFormat.Format32bppArgb);
            using (Graphics g = Graphics.FromImage(bmp))
            {
                g.SmoothingMode = SmoothingMode.AntiAlias;
                g.Clear(Color.Transparent);
                RectangleF body = new RectangleF(3, 3, 26, 26);
                using (GraphicsPath p = Theme.Round(body, 8))
                using (LinearGradientBrush b = new LinearGradientBrush(body,
                    Color.FromArgb(74, 168, 255), Color.FromArgb(0, 87, 184), 135f))
                    g.FillPath(b, p);

                using (Pen pen = new Pen(Color.FromArgb(235, 255, 255, 255), 2f))
                {
                    pen.StartCap = LineCap.Round;
                    pen.EndCap = LineCap.Round;
                    g.DrawLine(pen, 14, 10, 10, 19);
                    g.DrawLine(pen, 18, 10, 22, 19);
                    g.DrawLine(pen, 11, 20, 21, 20);
                }
                using (SolidBrush b = new SolidBrush(Color.White))
                {
                    g.FillEllipse(b, 12.5f, 7.5f, 7, 7);
                    g.FillEllipse(b, 6.5f, 17.5f, 7, 7);
                    g.FillEllipse(b, 18.5f, 17.5f, 7, 7);
                }
                using (SolidBrush ring = new SolidBrush(Color.White))
                    g.FillEllipse(ring, 21, 21, 10, 10);
                using (SolidBrush dot = new SolidBrush(running ? Theme.Ok : Color.FromArgb(142, 142, 147)))
                    g.FillEllipse(dot, 23, 23, 6, 6);
            }
            try { return Icon.FromHandle(bmp.GetHicon()); }
            catch { return SystemIcons.Application; }
        }

        public static void StatusPill(Graphics g, RectangleF r, string text, bool ok)
        {
            Color bg = ok ? Theme.OkSoft : Theme.Inset;
            Color fg = ok ? Theme.Ok : Theme.Muted;
            Theme.FillRound(g, r, r.Height / 2f, bg);
            using (Font f = Theme.FB(7.8f))
                Theme.Str(g, text, f, fg, r, StringAlignment.Center, StringAlignment.Center);
        }

        public static void SetCursor(Control c, Cursor cur)
        {
            if (c.Cursor != cur) c.Cursor = cur;
        }
    }

    // 无边框圆角窗口：Win11 走 DWM 圆角，老系统用 Region 兜底。
    class RoundedForm : Form
    {
        public float Radius = 20f;
        public float UiScale = 1f;

        protected float W { get { return ClientSize.Width / UiScale; } }
        protected float H { get { return ClientSize.Height / UiScale; } }

        public void SetLogicalSize(int w, int h)
        {
            try
            {
                using (Graphics g = CreateGraphics())
                {
                    UiScale = g.DpiX / 96f;
                    if (UiScale < 1f) UiScale = 1f;
                }
            }
            catch { UiScale = 1f; }
            Theme.UiScale = UiScale;
            ClientSize = new Size((int)Math.Round(w * UiScale), (int)Math.Round(h * UiScale));
        }

        protected Point LogicalPoint(Point p)
        {
            return new Point((int)Math.Round(p.X / UiScale), (int)Math.Round(p.Y / UiScale));
        }

        [System.Runtime.InteropServices.DllImport("dwmapi.dll")]
        static extern int DwmSetWindowAttribute(IntPtr hwnd, int attr, ref int value, int size);

        [System.Runtime.InteropServices.DllImport("user32.dll")]
        static extern bool ReleaseCapture();

        [System.Runtime.InteropServices.DllImport("user32.dll")]
        static extern IntPtr SendMessage(IntPtr hwnd, int msg, IntPtr wParam, IntPtr lParam);

        public void DragWindow()
        {
            ReleaseCapture();
            SendMessage(Handle, 0xA1, (IntPtr)2, IntPtr.Zero); // WM_NCLBUTTONDOWN / HTCAPTION
        }

        protected override CreateParams CreateParams
        {
            get
            {
                CreateParams cp = base.CreateParams;
                cp.ClassStyle |= 0x00020000; // CS_DROPSHADOW
                return cp;
            }
        }

        public RoundedForm()
        {
            FormBorderStyle = FormBorderStyle.None;
            StartPosition = FormStartPosition.CenterScreen;
            BackColor = Theme.Bg;
            AutoScaleMode = AutoScaleMode.None;
            SetStyle(ControlStyles.OptimizedDoubleBuffer | ControlStyles.AllPaintingInWmPaint |
                     ControlStyles.UserPaint | ControlStyles.ResizeRedraw, true);
            DoubleBuffered = true;
        }

        protected override void OnHandleCreated(EventArgs e)
        {
            base.OnHandleCreated(e);
            try
            {
                int pref = 2; // DWMWCP_ROUND
                DwmSetWindowAttribute(Handle, 33, ref pref, sizeof(int));
            }
            catch { }
            ApplyRegion();
        }

        protected override void OnShown(EventArgs e)
        {
            base.OnShown(e);
            if (StartPosition == FormStartPosition.CenterScreen)
            {
                Rectangle wa = Screen.FromControl(this).WorkingArea;
                Location = new Point(wa.Left + (wa.Width - Width) / 2, wa.Top + (wa.Height - Height) / 2);
            }
        }

        protected override void OnResize(EventArgs e)
        {
            base.OnResize(e);
            ApplyRegion();
        }

        void ApplyRegion()
        {
            if (Width <= 0 || Height <= 0) return;
            using (GraphicsPath p = Theme.Round(new RectangleF(0, 0, Width, Height), Radius * UiScale))
                Region = new Region(p);
        }

        protected override void OnPaintBackground(PaintEventArgs e)
        {
            // 自己画，避免闪烁
        }
    }
}

