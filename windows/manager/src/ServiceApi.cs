using System;
using System.ComponentModel;
using System.Runtime.InteropServices;
using System.Threading;
using Microsoft.Win32;

namespace FarmManager
{
    // 直接走 SCM 的细粒度权限，不用 ServiceController（它要 ALL_ACCESS）。
    // 安装器会给交互用户授予查询 / 启停 / 改配置，所以托盘以普通用户运行即可。
    static class ServiceApi
    {
        public const string Name = "farm-ui";

        const uint SC_MANAGER_CONNECT = 0x0001;
        const uint SERVICE_QUERY_STATUS = 0x0004;
        const uint SERVICE_START = 0x0010;
        const uint SERVICE_STOP = 0x0020;
        const uint SERVICE_CHANGE_CONFIG = 0x0002;
        const uint SERVICE_QUERY_CONFIG = 0x0001;
        const int SERVICE_CONTROL_STOP = 0x00000001;
        const int SC_STATUS_PROCESS_INFO = 0;
        const uint SERVICE_NO_CHANGE = 0xFFFFFFFF;
        const uint SERVICE_AUTO_START = 0x00000002;
        const uint SERVICE_DEMAND_START = 0x00000003;

        [StructLayout(LayoutKind.Sequential)]
        struct SERVICE_STATUS_PROCESS
        {
            public uint ServiceType;
            public uint CurrentState;
            public uint ControlsAccepted;
            public uint Win32ExitCode;
            public uint ServiceSpecificExitCode;
            public uint CheckPoint;
            public uint WaitHint;
            public uint ProcessId;
            public uint ServiceFlags;
        }

        [StructLayout(LayoutKind.Sequential)]
        struct SERVICE_STATUS
        {
            public uint ServiceType;
            public uint CurrentState;
            public uint ControlsAccepted;
            public uint Win32ExitCode;
            public uint ServiceSpecificExitCode;
            public uint CheckPoint;
            public uint WaitHint;
        }

        [DllImport("advapi32.dll", SetLastError = true, CharSet = CharSet.Unicode)]
        static extern IntPtr OpenSCManager(string machineName, string databaseName, uint access);

        [DllImport("advapi32.dll", SetLastError = true, CharSet = CharSet.Unicode)]
        static extern IntPtr OpenService(IntPtr scm, string name, uint access);

        [DllImport("advapi32.dll", SetLastError = true)]
        static extern bool QueryServiceStatusEx(IntPtr service, int infoLevel, IntPtr buffer, int bufSize, out int bytesNeeded);

        [DllImport("advapi32.dll", SetLastError = true, CharSet = CharSet.Unicode)]
        static extern bool StartService(IntPtr service, int argc, string[] argv);

        [DllImport("advapi32.dll", SetLastError = true)]
        static extern bool ControlService(IntPtr service, int control, ref SERVICE_STATUS status);

        [DllImport("advapi32.dll", SetLastError = true, CharSet = CharSet.Unicode)]
        static extern bool ChangeServiceConfig(IntPtr service, uint serviceType, uint startType, uint errorControl,
            string binaryPath, string loadOrderGroup, IntPtr tagId, string dependencies,
            string serviceStartName, string password, string displayName);

        [DllImport("advapi32.dll", SetLastError = true)]
        static extern bool CloseServiceHandle(IntPtr handle);

        public class Info
        {
            public bool Installed;
            public bool Running;
            public string State = "not_installed";
            public string StartType = "unknown";
            public string Detail = "";
            public bool Manageable { get { return Installed; } }
        }

        static string LastError()
        {
            int code = Marshal.GetLastWin32Error();
            return new Win32Exception(code).Message + " (" + code + ")";
        }

        public static Info Query()
        {
            Info info = new Info();
            IntPtr scm = OpenSCManager(null, null, SC_MANAGER_CONNECT);
            if (scm == IntPtr.Zero)
            {
                info.Detail = "打开服务管理器失败：" + LastError();
                return info;
            }
            IntPtr svc = IntPtr.Zero;
            try
            {
                svc = OpenService(scm, Name, SERVICE_QUERY_STATUS);
                if (svc == IntPtr.Zero)
                {
                    int code = Marshal.GetLastWin32Error();
                    if (code == 1060) { info.Installed = false; info.State = "not_installed"; }
                    else { info.Installed = true; info.State = "unknown"; info.Detail = "读取服务失败：" + LastError(); }
                    return info;
                }
                info.Installed = true;
                SERVICE_STATUS_PROCESS sp = new SERVICE_STATUS_PROCESS();
                int needed;
                int size = Marshal.SizeOf(typeof(SERVICE_STATUS_PROCESS));
                IntPtr buf = Marshal.AllocHGlobal(size);
                try
                {
                    if (!QueryServiceStatusEx(svc, SC_STATUS_PROCESS_INFO, buf, size, out needed))
                    {
                        info.State = "unknown";
                        info.Detail = "读取服务状态失败：" + LastError();
                        return info;
                    }
                    sp = (SERVICE_STATUS_PROCESS)Marshal.PtrToStructure(buf, typeof(SERVICE_STATUS_PROCESS));
                }
                finally { Marshal.FreeHGlobal(buf); }

                info.State = StateName(sp.CurrentState);
                info.Running = sp.CurrentState == 4; // SERVICE_RUNNING
                info.StartType = ReadStartType();
                return info;
            }
            finally
            {
                if (svc != IntPtr.Zero) CloseServiceHandle(svc);
                CloseServiceHandle(scm);
            }
        }

        static string StateName(uint s)
        {
            switch (s)
            {
                case 1: return "stopped";
                case 2: return "starting";
                case 3: return "stopping";
                case 4: return "running";
                case 5: return "continuing";
                case 6: return "pausing";
                case 7: return "paused";
                default: return "unknown";
            }
        }

        public static string ReadStartType()
        {
            try
            {
                using (RegistryKey k = Registry.LocalMachine.OpenSubKey(
                    @"SYSTEM\CurrentControlSet\Services\" + Name))
                {
                    if (k == null) return "unknown";
                    object v = k.GetValue("Start");
                    if (v is int)
                    {
                        int n = (int)v;
                        if (n == 2) return "auto";
                        if (n == 3) return "manual";
                        if (n == 4) return "disabled";
                    }
                }
            }
            catch { }
            return "unknown";
        }

        public static void Start()
        {
            using (ServiceHandle h = ServiceHandle.Open(SERVICE_START | SERVICE_QUERY_STATUS))
            {
                SERVICE_STATUS_PROCESS st = h.QueryStatus();
                if (st.CurrentState == 4) return;
                if (!StartService(h.Handle, 0, null))
                    throw new Exception("启动服务失败：" + LastError());
                h.WaitFor(4, 15000, "启动");
            }
        }

        public static void Stop()
        {
            using (ServiceHandle h = ServiceHandle.Open(SERVICE_STOP | SERVICE_QUERY_STATUS))
            {
                SERVICE_STATUS_PROCESS st = h.QueryStatus();
                if (st.CurrentState == 1) return;
                if (st.CurrentState != 3)
                {
                    SERVICE_STATUS dummy = new SERVICE_STATUS();
                    if (!ControlService(h.Handle, SERVICE_CONTROL_STOP, ref dummy))
                        throw new Exception("停止服务失败：" + LastError());
                }
                h.WaitFor(1, 15000, "停止");
            }
        }

        public static void Restart()
        {
            Stop();
            Start();
        }

        public static void SetAuto(bool on)
        {
            using (ServiceHandle h = ServiceHandle.Open(SERVICE_CHANGE_CONFIG | SERVICE_QUERY_CONFIG))
            {
                bool ok = ChangeServiceConfig(h.Handle, SERVICE_NO_CHANGE,
                    on ? SERVICE_AUTO_START : SERVICE_DEMAND_START,
                    SERVICE_NO_CHANGE, null, null, IntPtr.Zero, null, null, null, null);
                if (!ok) throw new Exception("修改启动类型失败：" + LastError());
            }
        }

        sealed class ServiceHandle : IDisposable
        {
            IntPtr scm;
            public IntPtr Handle;

            ServiceHandle() { }

            public static ServiceHandle Open(uint access)
            {
                ServiceHandle sh = new ServiceHandle();
                sh.scm = OpenSCManager(null, null, SC_MANAGER_CONNECT);
                if (sh.scm == IntPtr.Zero)
                    throw new Exception("打开服务管理器失败：" + LastError());
                sh.Handle = OpenService(sh.scm, Name, access);
                if (sh.Handle == IntPtr.Zero)
                {
                    string msg = LastError();
                    CloseServiceHandle(sh.scm);
                    throw new Exception("服务 " + Name + " 不可用：" + msg);
                }
                return sh;
            }

            public SERVICE_STATUS_PROCESS QueryStatus()
            {
                SERVICE_STATUS_PROCESS sp = new SERVICE_STATUS_PROCESS();
                int needed;
                int size = Marshal.SizeOf(typeof(SERVICE_STATUS_PROCESS));
                IntPtr buf = Marshal.AllocHGlobal(size);
                try
                {
                    if (!QueryServiceStatusEx(Handle, SC_STATUS_PROCESS_INFO, buf, size, out needed))
                        throw new Exception("读取服务状态失败：" + LastError());
                    sp = (SERVICE_STATUS_PROCESS)Marshal.PtrToStructure(buf, typeof(SERVICE_STATUS_PROCESS));
                }
                finally { Marshal.FreeHGlobal(buf); }
                return sp;
            }

            public void WaitFor(uint state, int timeoutMs, string verb)
            {
                DateTime deadline = DateTime.Now.AddMilliseconds(timeoutMs);
                while (DateTime.Now < deadline)
                {
                    SERVICE_STATUS_PROCESS st = QueryStatus();
                    if (st.CurrentState == state) return;
                    Thread.Sleep(250);
                }
                throw new Exception(verb + "服务超时");
            }

            public void Dispose()
            {
                if (Handle != IntPtr.Zero) CloseServiceHandle(Handle);
                if (scm != IntPtr.Zero) CloseServiceHandle(scm);
                Handle = IntPtr.Zero;
                scm = IntPtr.Zero;
            }
        }
    }
}

