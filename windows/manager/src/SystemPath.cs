using System;
using System.Collections.Generic;
using System.Runtime.InteropServices;
using Microsoft.Win32;

namespace FarmManager
{
    // 把安装目录写进机器级 PATH，让任意目录的终端都能直接敲 farm。
    // 只动 HKLM 的 Session Manager\Environment，不碰用户 PATH；卸载时按目录精确移除。
    static class SystemPath
    {
        const string EnvKey = @"SYSTEM\CurrentControlSet\Control\Session Manager\Environment";

        public static void Add(string dir)
        {
            string normalized = Normalize(dir);
            if (normalized.Length == 0) return;
            using (RegistryKey baseKey = RegistryKey.OpenBaseKey(RegistryHive.LocalMachine, RegistryView.Registry64))
            using (RegistryKey key = baseKey.OpenSubKey(EnvKey, true))
            {
                if (key == null) throw new Exception("无法打开系统环境变量注册表");
                List<string> parts = Split(Convert.ToString(
                    key.GetValue("Path", "", RegistryValueOptions.DoNotExpandEnvironmentNames)));
                parts.RemoveAll(delegate(string p) { return Same(p, normalized); });
                parts.Insert(0, normalized);
                Write(key, parts);
            }
            Broadcast();
        }

        public static void Remove(string dir)
        {
            string normalized = Normalize(dir);
            if (normalized.Length == 0) return;
            using (RegistryKey baseKey = RegistryKey.OpenBaseKey(RegistryHive.LocalMachine, RegistryView.Registry64))
            using (RegistryKey key = baseKey.OpenSubKey(EnvKey, true))
            {
                if (key == null) return;
                List<string> parts = Split(Convert.ToString(
                    key.GetValue("Path", "", RegistryValueOptions.DoNotExpandEnvironmentNames)));
                int removed = parts.RemoveAll(delegate(string p) { return Same(p, normalized); });
                if (removed == 0) return;
                Write(key, parts);
            }
            Broadcast();
        }

        static void Write(RegistryKey key, List<string> parts)
        {
            RegistryValueKind kind = RegistryValueKind.ExpandString;
            try
            {
                RegistryValueKind old = key.GetValueKind("Path");
                if (old == RegistryValueKind.String) kind = RegistryValueKind.String;
            }
            catch { }
            key.SetValue("Path", string.Join(";", parts.ToArray()), kind);
        }

        static List<string> Split(string path)
        {
            List<string> parts = new List<string>();
            if (string.IsNullOrEmpty(path)) return parts;
            string[] raw = path.Split(';');
            for (int i = 0; i < raw.Length; i++)
            {
                string p = raw[i].Trim();
                if (p.Length > 0) parts.Add(p);
            }
            return parts;
        }

        static string Normalize(string dir)
        {
            if (string.IsNullOrEmpty(dir)) return "";
            return dir.Trim().TrimEnd('\\');
        }

        static bool Same(string a, string b)
        {
            return string.Equals(Normalize(a), Normalize(b), StringComparison.OrdinalIgnoreCase);
        }

        [DllImport("user32.dll", SetLastError = true, CharSet = CharSet.Auto)]
        static extern IntPtr SendMessageTimeout(IntPtr hWnd, uint Msg, UIntPtr wParam,
            string lParam, uint fuFlags, uint uTimeout, out UIntPtr lpdwResult);

        static void Broadcast()
        {
            // WM_SETTINGCHANGE + SMTO_ABORTIFHUNG：让新开的终端/资源管理器拿到新 PATH。
            UIntPtr result;
            SendMessageTimeout(new IntPtr(0xffff), 0x001A, UIntPtr.Zero, "Environment",
                0x0002, 5000, out result);
        }
    }
}
