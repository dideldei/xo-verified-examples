using System;
using System.Diagnostics;
using System.IO;
using System.Text;
using System.Text.RegularExpressions;

internal static class WslClang {
    private static string Quote(string s) {
        return "\"" + s.Replace("\"", "\\\"") + "\"";
    }
    private static string Map(string path) {
        return Regex.Replace(path, @"(?i)([a-z]):[\\/]", m => "/mnt/" + m.Groups[1].Value.ToLowerInvariant() + "/");
    }
    private static int Main(string[] args) {
        var path = Map(AppDomain.CurrentDomain.BaseDirectory.Replace('\\', '/'));
        var root = path + "root/usr";
        var command = new StringBuilder("-d Ubuntu -- env " + Quote("LD_LIBRARY_PATH=" + root + "/lib/x86_64-linux-gnu"));
        var link = Array.IndexOf(args, "-fuse-ld=lld") >= 0;
        if (link) {
            var outputIndex = Array.IndexOf(args, "-o") + 1;
            if (outputIndex == 0 || outputIndex == args.Length) {
                Console.Error.WriteLine("Missing PE output path");
                return 2;
            }
            command.Append(' ').Append(Quote(root + "/lib/llvm-18/bin/ld.lld"));
            command.Append(" -m i386pep --entry mainCRTStartup --subsystem console --gc-sections --no-insert-timestamp -o ");
            command.Append(Quote(Map(args[outputIndex]).Replace('\\', '/')));
            foreach (var arg in args) {
                if (arg.EndsWith(".obj") || arg.EndsWith(".o"))
                    command.Append(' ').Append(Quote(Map(arg).Replace('\\', '/')));
            }
            var lib = root + "/x86_64-w64-mingw32/lib/";
            foreach (var name in new[] {"crt2.o", "libmingw32.a", "libmingwex.a", "libmsvcrt.a"})
                command.Append(' ').Append(Quote(lib + name));
            var gcc = Path.Combine(AppDomain.CurrentDomain.BaseDirectory, "root/usr/lib/gcc/x86_64-w64-mingw32");
            var versions = Directory.GetDirectories(gcc, "*-posix");
            if (versions.Length != 1) {
                Console.Error.WriteLine("Expected one MinGW POSIX GCC directory for libgcc.a");
                return 2;
            }
            command.Append(' ').Append(Quote(Map(Path.Combine(versions[0], "libgcc.a")).Replace('\\', '/')));
            foreach (var arg in args) {
                if (arg.StartsWith("-l"))
                    command.Append(' ').Append(Quote(lib + "lib" + arg.Substring(2) + ".a"));
            }
        } else {
            command.Append(' ').Append(Quote(root + "/lib/llvm-18/bin/clang"));
            command.Append(" -isystem ").Append(Quote(root + "/x86_64-w64-mingw32/include"));
            foreach (var arg in args) {
                if ((arg.EndsWith("xo_cbind_in.c") || Regex.IsMatch(arg, @"[\\/]cffi[\\/]cgc[\\/].*\.c$")) && File.Exists(arg))
                    File.WriteAllText(arg, Map(File.ReadAllText(arg)));
                var mapped = Map(arg);
                if (mapped != arg) mapped = mapped.Replace('\\', '/');
                command.Append(' ').Append(Quote(mapped));
            }
            if (Array.IndexOf(args, "-c") >= 0)
                command.Append(" --target=x86_64-w64-windows-gnu");
        }
        var process = Process.Start(new ProcessStartInfo("wsl.exe", command.ToString()) {
            RedirectStandardOutput = true, UseShellExecute = false
        });
        var stdout = process.StandardOutput.ReadToEnd();
        process.WaitForExit();
        Console.Write(Regex.Replace(stdout, @"/mnt/([a-z])/", m => m.Groups[1].Value.ToUpperInvariant() + ":/"));
        return process.ExitCode;
    }
}
