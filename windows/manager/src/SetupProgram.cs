using System;
using System.Windows.Forms;

namespace FarmManager
{
    static class SetupProgram
    {
        [STAThread]
        static void Main(string[] args)
        {
            bool uninstall = false;
            if (args != null)
            {
                for (int i = 0; i < args.Length; i++)
                    if (string.Equals(args[i], "--uninstall", StringComparison.OrdinalIgnoreCase))
                        uninstall = true;
            }
            string name = AppDomain.CurrentDomain.FriendlyName;
            if (name.IndexOf("uninstall", StringComparison.OrdinalIgnoreCase) >= 0)
                uninstall = true;

            try { SetProcessDPIAware(); } catch { }
            Application.EnableVisualStyles();
            Application.SetCompatibleTextRenderingDefault(false);
            Theme.Init();
            AppConfig.Load();
            Application.Run(new SetupForm(uninstall));
        }

        [System.Runtime.InteropServices.DllImport("user32.dll")]
        static extern bool SetProcessDPIAware();
    }
}

