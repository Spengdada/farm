using System;
using System.Drawing;
using System.Drawing.Drawing2D;
using System.Drawing.Text;
using System.Windows.Forms;
using Microsoft.Win32;

namespace FarmManager
{
    // 全端总控桌面端的视觉底座：颜色、字体、圆角、文字绘制。
    // 视觉风格自包含，走一套更接近 macOS 的浅色/深色体系。
    static class Theme
    {
        public static bool Dark = false;

        public static Color Bg;
        public static Color Card;
        public static Color Inset;
        public static Color Text;
        public static Color Text2;
        public static Color Muted;
        public static Color Faint;
        public static Color Border;
        public static Color Accent;
        public static Color AccentHover;
        public static Color Ok;
        public static Color OkSoft;
        public static Color Warn;
        public static Color Err;
        public static Color ErrSoft;

        public static string Family = "Microsoft YaHei UI";

        public static void Init()
        {
            Dark = ReadDark();
            if (Dark)
            {
                Bg = Color.FromArgb(28, 28, 30);
                Card = Color.FromArgb(44, 44, 46);
                Inset = Color.FromArgb(58, 58, 60);
                Text = Color.FromArgb(245, 245, 247);
                Text2 = Color.FromArgb(209, 209, 214);
                Muted = Color.FromArgb(152, 152, 157);
                Faint = Color.FromArgb(124, 124, 129);
                Border = Color.FromArgb(58, 58, 62);
                Accent = Color.FromArgb(10, 132, 255);
                AccentHover = Color.FromArgb(64, 156, 255);
                Ok = Color.FromArgb(48, 209, 88);
                OkSoft = Color.FromArgb(32, 48, 209, 88);
                Warn = Color.FromArgb(255, 214, 10);
                Err = Color.FromArgb(255, 69, 58);
                ErrSoft = Color.FromArgb(40, 255, 69, 58);
            }
            else
            {
                Bg = Color.FromArgb(245, 245, 247);
                Card = Color.White;
                Inset = Color.FromArgb(242, 242, 247);
                Text = Color.FromArgb(29, 29, 31);
                Text2 = Color.FromArgb(58, 58, 60);
                Muted = Color.FromArgb(134, 134, 139);
                Faint = Color.FromArgb(167, 167, 172);
                Border = Color.FromArgb(227, 227, 232);
                Accent = Color.FromArgb(0, 113, 227);
                AccentHover = Color.FromArgb(0, 119, 237);
                Ok = Color.FromArgb(52, 199, 89);
                OkSoft = Color.FromArgb(26, 52, 199, 89);
                Warn = Color.FromArgb(255, 159, 10);
                Err = Color.FromArgb(255, 59, 48);
                ErrSoft = Color.FromArgb(22, 255, 59, 48);
            }

            Family = PickFamily();
        }

        static bool ReadDark()
        {
            try
            {
                using (RegistryKey k = Registry.CurrentUser.OpenSubKey(
                    @"Software\Microsoft\Windows\CurrentVersion\Themes\Personalize"))
                {
                    if (k == null) return false;
                    object v = k.GetValue("AppsUseLightTheme");
                    if (v is int) return (int)v == 0;
                }
            }
            catch { }
            return false;
        }

        static string PickFamily()
        {
            string[] wanted = new string[] { "MiSans", "HarmonyOS Sans SC", "PingFang SC", "Microsoft YaHei UI" };
            try
            {
                using (InstalledFontCollection fc = new InstalledFontCollection())
                {
                    for (int i = 0; i < wanted.Length; i++)
                    {
                        for (int j = 0; j < fc.Families.Length; j++)
                        {
                            if (string.Equals(fc.Families[j].Name, wanted[i], StringComparison.OrdinalIgnoreCase))
                                return wanted[i];
                        }
                    }
                }
            }
            catch { }
            return "Microsoft YaHei UI";
        }

        public static Font F(float size)
        {
            return new Font(Family, size, FontStyle.Regular, GraphicsUnit.Point);
        }

        public static Font FB(float size)
        {
            return new Font(Family, size, FontStyle.Bold, GraphicsUnit.Point);
        }

        public static GraphicsPath Round(RectangleF r, float radius)
        {
            GraphicsPath p = new GraphicsPath();
            if (radius <= 0.1f)
            {
                p.AddRectangle(r);
                return p;
            }
            float d = radius * 2f;
            if (d > r.Width) d = r.Width;
            if (d > r.Height) d = r.Height;
            p.AddArc(r.X, r.Y, d, d, 180, 90);
            p.AddArc(r.Right - d, r.Y, d, d, 270, 90);
            p.AddArc(r.Right - d, r.Bottom - d, d, d, 0, 90);
            p.AddArc(r.X, r.Bottom - d, d, d, 90, 90);
            p.CloseFigure();
            return p;
        }

        public static void FillRound(Graphics g, RectangleF r, float radius, Color c)
        {
            using (GraphicsPath p = Round(r, radius))
            using (SolidBrush b = new SolidBrush(c))
                g.FillPath(b, p);
        }

        public static void DrawRound(Graphics g, RectangleF r, float radius, Color fill, Color border, float borderWidth)
        {
            using (GraphicsPath p = Round(r, radius))
            {
                using (SolidBrush b = new SolidBrush(fill))
                    g.FillPath(b, p);
                if (borderWidth > 0)
                {
                    using (Pen pen = new Pen(border, borderWidth))
                        g.DrawPath(pen, p);
                }
            }
        }

        public static void Shadow(Graphics g, RectangleF r, float radius)
        {
            if (Dark) return;
            for (int i = 3; i >= 1; i--)
            {
                RectangleF rr = new RectangleF(r.X - i, r.Y - i + 2, r.Width + i * 2, r.Height + i * 2);
                using (GraphicsPath p = Round(rr, radius + i))
                using (SolidBrush b = new SolidBrush(Color.FromArgb(7, 0, 0, 0)))
                    g.FillPath(b, p);
            }
        }

        public static float UiScale = 1f;

        static void DrawStringScaled(Graphics g, string s, Font f, Color c, RectangleF r, StringFormat sf)
        {
            if (UiScale <= 1.001f)
            {
                using (SolidBrush b = new SolidBrush(c))
                    g.DrawString(s, f, b, r, sf);
                return;
            }
            GraphicsState state = g.Save();
            g.ResetTransform();
            RectangleF rr = new RectangleF(r.X * UiScale, r.Y * UiScale, r.Width * UiScale, r.Height * UiScale);
            try
            {
                using (SolidBrush b = new SolidBrush(c))
                    g.DrawString(s, f, b, rr, sf);
            }
            finally { g.Restore(state); }
        }

        public static void Str(Graphics g, string s, Font f, Color c, RectangleF r,
            StringAlignment h = StringAlignment.Near, StringAlignment v = StringAlignment.Center)
        {
            using (StringFormat sf = new StringFormat())
            {
                sf.Alignment = h;
                sf.LineAlignment = v;
                sf.Trimming = StringTrimming.EllipsisCharacter;
                sf.FormatFlags = StringFormatFlags.NoWrap;
                DrawStringScaled(g, s, f, c, r, sf);
            }
        }

        public static void TextWrap(Graphics g, string s, Font f, Color c, RectangleF r,
            StringAlignment h = StringAlignment.Near, StringAlignment v = StringAlignment.Near)
        {
            using (StringFormat sf = new StringFormat())
            {
                sf.Alignment = h;
                sf.LineAlignment = v;
                sf.Trimming = StringTrimming.EllipsisWord;
                DrawStringScaled(g, s, f, c, r, sf);
            }
        }

        public static void TextMono(Graphics g, string s, Font f, Color c, RectangleF r,
            StringAlignment h = StringAlignment.Near, StringAlignment v = StringAlignment.Center)
        {
            using (StringFormat sf = new StringFormat())
            {
                sf.Alignment = h;
                sf.LineAlignment = v;
                sf.Trimming = StringTrimming.EllipsisCharacter;
                sf.FormatFlags = StringFormatFlags.NoWrap;
                DrawStringScaled(g, s, f, c, r, sf);
            }
        }

        public static Font Mono(float size)
        {
            return new Font("Cascadia Code", size, FontStyle.Regular, GraphicsUnit.Point);
        }

        public static Graphics Prepare(Graphics g)
        {
            g.SmoothingMode = SmoothingMode.AntiAlias;
            g.TextRenderingHint = TextRenderingHint.ClearTypeGridFit;
            g.PixelOffsetMode = PixelOffsetMode.HighQuality;
            return g;
        }
    }
}
