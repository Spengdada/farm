using System;
using System.Collections.Generic;
using System.IO;
using System.Text;
using Microsoft.Win32;

namespace FarmManager
{
    static class AppConfig
    {
        public static string DataDir = Path.Combine(
            Environment.GetFolderPath(Environment.SpecialFolder.CommonApplicationData), "farm-console");
        public static string InstallDir = "";
        public static int Port = 8787;
        public static string Version = "1.0.0";
        public static string ExeDir = AppDomain.CurrentDomain.BaseDirectory;

        public static string IniPath { get { return Path.Combine(DataDir, "console.ini"); } }
        public static string PasswordPath { get { return Path.Combine(DataDir, "ui-password"); } }
        public static string ConfigPath { get { return Path.Combine(DataDir, "cli.yaml"); } }
        public static string LogPath { get { return Path.Combine(DataDir, "ui.log"); } }

        public static string Url { get { return "http://127.0.0.1:" + Port; } }
        public static string LoginUrl { get { return Url + "/login"; } }

        public static void Load()
        {
            if (string.IsNullOrEmpty(InstallDir)) InstallDir = ExeDir.TrimEnd('\\');
            try
            {
                if (File.Exists(IniPath))
                {
                    string[] lines = File.ReadAllLines(IniPath, Encoding.UTF8);
                    for (int i = 0; i < lines.Length; i++)
                    {
                        string line = lines[i].Trim();
                        if (line.Length == 0 || line.StartsWith("#") || line.StartsWith(";")) continue;
                        int eq = line.IndexOf('=');
                        if (eq <= 0) continue;
                        string k = line.Substring(0, eq).Trim().ToLowerInvariant();
                        string v = line.Substring(eq + 1).Trim();
                        if (k == "port")
                        {
                            int p;
                            if (int.TryParse(v, out p) && p > 0 && p < 65536) Port = p;
                        }
                        else if (k == "installdir" && v.Length > 0) InstallDir = v;
                        else if (k == "version" && v.Length > 0) Version = v;
                    }
                }
            }
            catch { }
        }

        public static void Save()
        {
            try
            {
                Directory.CreateDirectory(DataDir);
                StringBuilder sb = new StringBuilder();
                sb.AppendLine("# 全端总控 · 桌面端配置（安装器维护）");
                sb.AppendLine("Port=" + Port);
                sb.AppendLine("InstallDir=" + InstallDir);
                sb.AppendLine("Version=" + Version);
                File.WriteAllText(IniPath, sb.ToString(), new UTF8Encoding(false));
            }
            catch { }
        }

        public static string ReadPassword()
        {
            try
            {
                if (!File.Exists(PasswordPath)) return "";
                return File.ReadAllText(PasswordPath, Encoding.UTF8).Trim();
            }
            catch { return ""; }
        }

        public static bool TrayAutoStart()
        {
            try
            {
                using (RegistryKey k = Registry.CurrentUser.OpenSubKey(
                    @"Software\Microsoft\Windows\CurrentVersion\Run"))
                {
                    if (k == null) return false;
                    return k.GetValue("FarmConsoleTray") != null;
                }
            }
            catch { return false; }
        }

        public static void SetTrayAutoStart(bool on)
        {
            using (RegistryKey k = Registry.CurrentUser.CreateSubKey(
                @"Software\Microsoft\Windows\CurrentVersion\Run"))
            {
                if (on)
                    k.SetValue("FarmConsoleTray", "\"" + Path.Combine(InstallDir, "FarmManager.exe") + "\" --tray");
                else
                    k.DeleteValue("FarmConsoleTray", false);
            }
        }

        public static string FarmExe { get { return Path.Combine(InstallDir, "farm.exe"); } }

        public static string ReadAllTextSafe(string path)
        {
            try { return File.Exists(path) ? File.ReadAllText(path, Encoding.UTF8) : ""; }
            catch { return ""; }
        }

        public static Dictionary<string, string> ReadIni(string path)
        {
            Dictionary<string, string> d = new Dictionary<string, string>(StringComparer.OrdinalIgnoreCase);
            try
            {
                if (!File.Exists(path)) return d;
                foreach (string raw in File.ReadAllLines(path, Encoding.UTF8))
                {
                    string line = raw.Trim();
                    if (line.Length == 0 || line.StartsWith("#") || line.StartsWith(";")) continue;
                    int eq = line.IndexOf('=');
                    if (eq <= 0) continue;
                    d[line.Substring(0, eq).Trim()] = line.Substring(eq + 1).Trim();
                }
            }
            catch { }
            return d;
        }
    }
}

