using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.IO;
using System.Reflection;
using System.Text;
using System.Threading;
using Microsoft.Win32;

namespace FarmManager
{
    class InstallOptions
    {
        public string Dir = @"C:\Program Files\farm-console";
        public int Port = 8787;
        public bool ServiceAuto = true;
        public bool TrayAuto = true;
        public bool DesktopShortcut = true;
    }

    static class SetupEngine
    {
        public const string UninstallKey = @"SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\farm-console";

        public static bool IsAdmin()
        {
            try
            {
                System.Security.Principal.WindowsIdentity id = System.Security.Principal.WindowsIdentity.GetCurrent();
                System.Security.Principal.WindowsPrincipal p = new System.Security.Principal.WindowsPrincipal(id);
                return p.IsInRole(System.Security.Principal.WindowsBuiltInRole.Administrator);
            }
            catch { return false; }
        }

        public static void Install(InstallOptions o, Action<int, string> step)
        {
            if (!IsAdmin()) throw new Exception("安装需要管理员权限。请右键以管理员身份运行。");
            if (!Path.IsPathRooted(o.Dir)) throw new Exception("安装目录必须是绝对路径。");
            if (o.Port < 1 || o.Port > 65535) throw new Exception("端口必须在 1–65535 之间。");

            step(2, "准备安装目录");
            Directory.CreateDirectory(o.Dir);

            step(6, "停止正在运行的托盘");
            StopManager(o.Dir);

            step(10, "移除旧版服务");
            string oldFarm = Path.Combine(o.Dir, "farm.exe");
            if (File.Exists(oldFarm))
            {
                RunQuiet(oldFarm, "ui --service uninstall", o.Dir);
                Thread.Sleep(1200);
            }
            if (ServiceApi.Query().Installed)
            {
                RunQuiet("sc.exe", "stop farm-ui", o.Dir);
                RunQuiet("sc.exe", "delete farm-ui", o.Dir);
            }

            step(18, "释放程序文件");
            Extract("farm.exe", Path.Combine(o.Dir, "farm.exe"));
            Extract("FarmManager.exe", Path.Combine(o.Dir, "FarmManager.exe"));
            Extract("Uninstall.exe", Path.Combine(o.Dir, "Uninstall.exe"));
            try { Extract("farm.ico", Path.Combine(o.Dir, "farm.ico")); } catch { }

            step(30, "准备控制台配置");
            Directory.CreateDirectory(AppConfig.DataDir);
            bool hasConfig = File.Exists(AppConfig.ConfigPath);
            if (!hasConfig)
            {
                string userCfg = Path.Combine(
                    Environment.GetFolderPath(Environment.SpecialFolder.UserProfile), @".farm\cli.yaml");
                if (File.Exists(userCfg))
                {
                    File.Copy(userCfg, AppConfig.ConfigPath, true);
                    hasConfig = true;
                }
            }

            step(38, "生成登录密码");
            try
            {
                // 用户级 farm ui 已经设过密码时直接沿用，避免装个桌面端又换一把。
                string userPw = Path.Combine(
                    Environment.GetFolderPath(Environment.SpecialFolder.UserProfile), @".farm\ui-password");
                if (!File.Exists(AppConfig.PasswordPath) && File.Exists(userPw))
                    File.Copy(userPw, AppConfig.PasswordPath, true);
                if (!File.Exists(AppConfig.PasswordPath))
                    RunQuiet(Path.Combine(o.Dir, "farm.exe"),
                        "ui password --config \"" + AppConfig.ConfigPath + "\"", o.Dir);
            }
            catch { }
            if (File.Exists(AppConfig.PasswordPath))
                RunQuiet("icacls.exe", "\"" + AppConfig.PasswordPath + "\" /grant *S-1-5-32-545:R", o.Dir);

            step(42, "注册系统路径");
            SystemPath.Add(o.Dir);

            step(48, "写入桌面端配置");
            AppConfig.InstallDir = o.Dir;
            AppConfig.Port = o.Port;
            AppConfig.Version = "1.0.0";
            AppConfig.Save();

            step(58, "注册控制台服务");
            string args = "ui --service install --addr 127.0.0.1:" + o.Port +
                " --config \"" + AppConfig.ConfigPath + "\"" +
                " --log-file \"" + AppConfig.LogPath + "\"";
            RunExe(Path.Combine(o.Dir, "farm.exe"), args, o.Dir);
            step(72, "授权托盘管理服务");
            string sddl = "D:(A;;CCDCLCSWRPWPDTLOCRSDRCWDWO;;;SY)" +
                          "(A;;CCDCLCSWRPWPDTLOCRSDRCWDWO;;;BA)" +
                          "(A;;CCDCLCSWRPWPDTLOCRRC;;;IU)";
            RunQuiet("sc.exe", "sdset farm-ui \"" + sddl + "\"", o.Dir);
            if (!o.ServiceAuto)
                RunQuiet("sc.exe", "config farm-ui start= demand", o.Dir);

            step(82, "创建快捷方式");
            string desktop = Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.DesktopDirectory),
                "全端总控.lnk");
            string startDir = Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.Programs), "全端总控");
            if (o.DesktopShortcut) CreateShortcut(desktop, Path.Combine(o.Dir, "FarmManager.exe"), o.Dir);
            Directory.CreateDirectory(startDir);
            CreateShortcut(Path.Combine(startDir, "全端总控.lnk"), Path.Combine(o.Dir, "FarmManager.exe"), o.Dir);
            CreateShortcut(Path.Combine(startDir, "卸载全端总控.lnk"), Path.Combine(o.Dir, "Uninstall.exe"), o.Dir);

            step(90, "写入卸载信息");
            WriteUninstallRegistry(o);
            if (o.TrayAuto) AppConfig.SetTrayAutoStart(true);
            else AppConfig.SetTrayAutoStart(false);

            step(100, "安装完成");
        }

        public static void Uninstall(string dir, bool keepData, Action<int, string> step)
        {
            step(5, "停止托盘");
            StopManager(dir);
            step(20, "停止并移除服务");
            string farm = Path.Combine(dir, "farm.exe");
            if (File.Exists(farm))
            {
                RunQuiet(farm, "ui --service uninstall", dir);
                Thread.Sleep(1500);
            }
            step(30, "移除系统路径");
            SystemPath.Remove(dir);
            step(45, "清理开机启动");
            try { AppConfig.SetTrayAutoStart(false); } catch { }
            step(58, "删除快捷方式");
            TryDelete(Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.DesktopDirectory), "全端总控.lnk"));
            string startDir = Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.Programs), "全端总控");
            TryDelete(Path.Combine(startDir, "全端总控.lnk"));
            TryDelete(Path.Combine(startDir, "卸载全端总控.lnk"));
            try { if (Directory.Exists(startDir)) Directory.Delete(startDir, true); } catch { }
            step(70, "移除卸载登记");
            try { Registry.LocalMachine.DeleteSubKeyTree(UninstallKey, false); } catch { }
            step(82, "清理程序文件");
            if (!keepData)
            {
                try { if (Directory.Exists(AppConfig.DataDir)) Directory.Delete(AppConfig.DataDir, true); } catch { }
            }
            step(100, "卸载完成");
        }

        public static bool PortInUse(int port)
        {
            try
            {
                System.Net.IPEndPoint[] listeners = System.Net.NetworkInformation.IPGlobalProperties
                    .GetIPGlobalProperties().GetActiveTcpListeners();
                for (int i = 0; i < listeners.Length; i++)
                    if (listeners[i].Port == port) return true;
            }
            catch { }
            return false;
        }

        static void StopManager(string dir)
        {
            Process[] ps = Process.GetProcessesByName("FarmManager");
            for (int i = 0; i < ps.Length; i++)
            {
                try
                {
                    string path = ps[i].MainModule.FileName;
                    if (!string.Equals(Path.GetFullPath(path), Path.GetFullPath(Path.Combine(dir, "FarmManager.exe")),
                        StringComparison.OrdinalIgnoreCase)) continue;
                    ps[i].CloseMainWindow();
                    if (!ps[i].WaitForExit(1500)) ps[i].Kill();
                }
                catch { }
                finally { ps[i].Dispose(); }
            }
        }

        static void CreateShortcut(string lnk, string target, string workdir)
        {
            try
            {
                Directory.CreateDirectory(Path.GetDirectoryName(lnk));
                Type t = Type.GetTypeFromProgID("WScript.Shell");
                object shell = Activator.CreateInstance(t);
                object sc = t.InvokeMember("CreateShortcut", System.Reflection.BindingFlags.InvokeMethod,
                    null, shell, new object[] { lnk });
                Type st = sc.GetType();
                st.InvokeMember("TargetPath", System.Reflection.BindingFlags.SetProperty, null, sc, new object[] { target });
                st.InvokeMember("WorkingDirectory", System.Reflection.BindingFlags.SetProperty, null, sc, new object[] { workdir });
                st.InvokeMember("IconLocation", System.Reflection.BindingFlags.SetProperty, null, sc,
                    new object[] { Path.Combine(workdir, "farm.ico") });
                st.InvokeMember("Save", System.Reflection.BindingFlags.InvokeMethod, null, sc, null);
            }
            catch { }
        }

        static void WriteUninstallRegistry(InstallOptions o)
        {
            using (RegistryKey k = Registry.LocalMachine.CreateSubKey(UninstallKey))
            {
                k.SetValue("DisplayName", "全端总控");
            k.SetValue("DisplayVersion", "1.0.0");
                k.SetValue("Publisher", "farm");
                k.SetValue("InstallLocation", o.Dir);
                k.SetValue("DisplayIcon", Path.Combine(o.Dir, "farm.ico"));
                k.SetValue("UninstallString", "\"" + Path.Combine(o.Dir, "Uninstall.exe") + "\"");
                k.SetValue("NoModify", 1, RegistryValueKind.DWord);
                k.SetValue("NoRepair", 1, RegistryValueKind.DWord);
            }
        }

        public static void ScheduleSelfDelete(string dir)
        {
            try
            {
                string cmd = "/c ping -n 5 127.0.0.1 >nul & rmdir /s /q \"" + dir + "\"";
                ProcessStartInfo psi = new ProcessStartInfo("cmd.exe", cmd);
                psi.UseShellExecute = false;
                psi.CreateNoWindow = true;
                Process.Start(psi);
            }
            catch { }
        }

        static void TryDelete(string path)
        {
            try { if (File.Exists(path)) File.Delete(path); } catch { }
        }

        static void Extract(string resource, string dest)
        {
            for (int attempt = 0; attempt < 6; attempt++)
            {
                try
                {
                    using (Stream s = Assembly.GetExecutingAssembly().GetManifestResourceStream(resource))
                    {
                        if (s == null) throw new Exception("安装包缺少文件：" + resource);
                        using (FileStream f = File.Create(dest))
                            s.CopyTo(f);
                        return;
                    }
                }
                catch (IOException)
                {
                    if (attempt == 5) throw;
                    Thread.Sleep(500);
                }
            }
        }

        static void RunExe(string exe, string args, string workdir)
        {
            ProcessStartInfo psi = new ProcessStartInfo(exe, args);
            psi.UseShellExecute = false;
            psi.CreateNoWindow = true;
            psi.WorkingDirectory = workdir;
            psi.RedirectStandardOutput = true;
            psi.RedirectStandardError = true;
            using (Process p = Process.Start(psi))
            {
                string outp = p.StandardOutput.ReadToEnd();
                string err = p.StandardError.ReadToEnd();
                p.WaitForExit();
                if (p.ExitCode != 0)
                    throw new Exception("执行失败（" + p.ExitCode + "）：" + (err.Length > 0 ? err : outp));
            }
        }

        static void RunQuiet(string exe, string args, string workdir)
        {
            try { RunExe(exe, args, workdir); }
            catch { }
        }
    }
}



