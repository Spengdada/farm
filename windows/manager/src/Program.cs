using System;
using System.Threading;
using System.Windows.Forms;

namespace FarmManager
{
    static class Program
    {
        public static EventWaitHandle ShowEvent;

        [STAThread]
        static void Main(string[] args)
        {
            bool trayOnly = false;
            bool previewPopover = false;
            if (args != null)
            {
                for (int i = 0; i < args.Length; i++)
                {
                    if (string.Equals(args[i], "--tray", StringComparison.OrdinalIgnoreCase) ||
                        string.Equals(args[i], "-tray", StringComparison.OrdinalIgnoreCase))
                        trayOnly = true;
                    if (string.Equals(args[i], "--popover", StringComparison.OrdinalIgnoreCase))
                        previewPopover = true;
                }
            }

            try { SetProcessDPIAware(); } catch { }
            Application.EnableVisualStyles();
            Application.SetCompatibleTextRenderingDefault(false);
            Theme.Init();
            AppConfig.Load();

            bool created;
            Mutex mutex = new Mutex(true, @"Local\FarmConsoleManager", out created);
            if (!created)
            {
                try
                {
                    using (EventWaitHandle ev = EventWaitHandle.OpenExisting(@"Local\FarmConsoleShowManager"))
                        ev.Set();
                }
                catch { }
                return;
            }

            bool evCreated;
            ShowEvent = new EventWaitHandle(false, EventResetMode.AutoReset,
                @"Local\FarmConsoleShowManager", out evCreated);

            TrayContext ctx = new TrayContext(!trayOnly);
            if (previewPopover) ctx.ShowPopoverPreview();
            Application.Run(ctx);

            GC.KeepAlive(mutex);
        }

        [System.Runtime.InteropServices.DllImport("user32.dll")]
        static extern bool SetProcessDPIAware();
    }
}


