using System;
using System.ComponentModel;
using System.Runtime.InteropServices;
using System.Text;

namespace GptWeb2Api.Windows
{
    /// <summary>
    /// Starts a process on a non-input Win32 desktop. The process remains a
    /// normal headed GUI application, but its windows are not attached to the
    /// operator's interactive desktop.
    /// </summary>
    public static class HiddenDesktopProcess
    {
        private const uint StandardRightsRequired = 0x000F0000;
        private const uint DesktopAllAccess = StandardRightsRequired | 0x000001FF;
        private const uint StartfUseShowWindow = 0x00000001;
        private const uint StartfUseStdHandles = 0x00000100;
        private const short SwHide = 0;
        private const uint CreateNewProcessGroup = 0x00000200;
        private const uint GenericRead = 0x80000000;
        private const uint GenericWrite = 0x40000000;
        private const uint FileShareRead = 0x00000001;
        private const uint FileShareWrite = 0x00000002;
        private const uint FileShareDelete = 0x00000004;
        private const uint OpenExisting = 3;
        private const uint OpenAlways = 4;
        private const uint FileAttributeNormal = 0x00000080;
        private const uint FileEnd = 2;
        private const uint WaitObject0 = 0;
        private static readonly IntPtr InvalidHandleValue = new IntPtr(-1);

        [StructLayout(LayoutKind.Sequential)]
        private struct SecurityAttributes
        {
            public int Length;
            public IntPtr SecurityDescriptor;
            [MarshalAs(UnmanagedType.Bool)] public bool InheritHandle;
        }

        [StructLayout(LayoutKind.Sequential, CharSet = CharSet.Unicode)]
        private struct StartupInfo
        {
            public int Size;
            public string Reserved;
            public string Desktop;
            public string Title;
            public uint X;
            public uint Y;
            public uint XSize;
            public uint YSize;
            public uint XCountChars;
            public uint YCountChars;
            public uint FillAttribute;
            public uint Flags;
            public short ShowWindow;
            public short Reserved2Size;
            public IntPtr Reserved2;
            public IntPtr StdInput;
            public IntPtr StdOutput;
            public IntPtr StdError;
        }

        [StructLayout(LayoutKind.Sequential)]
        private struct ProcessInformation
        {
            public IntPtr Process;
            public IntPtr Thread;
            public uint ProcessId;
            public uint ThreadId;
        }

        [DllImport("user32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
        private static extern IntPtr CreateDesktopW(
            string desktop,
            IntPtr device,
            IntPtr deviceMode,
            uint flags,
            uint desiredAccess,
            IntPtr securityAttributes);

        [DllImport("user32.dll", SetLastError = true)]
        [return: MarshalAs(UnmanagedType.Bool)]
        private static extern bool CloseDesktop(IntPtr desktop);

        [DllImport("kernel32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
        private static extern IntPtr CreateFileW(
            string fileName,
            uint desiredAccess,
            uint shareMode,
            ref SecurityAttributes securityAttributes,
            uint creationDisposition,
            uint flagsAndAttributes,
            IntPtr templateFile);

        [DllImport("kernel32.dll", SetLastError = true)]
        [return: MarshalAs(UnmanagedType.Bool)]
        private static extern bool SetFilePointerEx(
            IntPtr file,
            long distance,
            out long newPosition,
            uint moveMethod);

        [DllImport("kernel32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
        [return: MarshalAs(UnmanagedType.Bool)]
        private static extern bool CreateProcessW(
            string applicationName,
            StringBuilder commandLine,
            IntPtr processAttributes,
            IntPtr threadAttributes,
            [MarshalAs(UnmanagedType.Bool)] bool inheritHandles,
            uint creationFlags,
            IntPtr environment,
            string currentDirectory,
            ref StartupInfo startupInfo,
            out ProcessInformation processInformation);

        [DllImport("kernel32.dll", SetLastError = true)]
        [return: MarshalAs(UnmanagedType.Bool)]
        private static extern bool CloseHandle(IntPtr handle);

        [DllImport("kernel32.dll", SetLastError = true)]
        private static extern uint WaitForSingleObject(IntPtr handle, uint milliseconds);

        [DllImport("kernel32.dll", SetLastError = true)]
        [return: MarshalAs(UnmanagedType.Bool)]
        private static extern bool GetExitCodeProcess(IntPtr process, out uint exitCode);

        public static int Start(
            string applicationPath,
            string arguments,
            string workingDirectory,
            string standardOutputPath,
            string standardErrorPath,
            string desktopName)
        {
            Require(applicationPath, "applicationPath");
            Require(workingDirectory, "workingDirectory");
            Require(standardOutputPath, "standardOutputPath");
            Require(standardErrorPath, "standardErrorPath");
            Require(desktopName, "desktopName");
            if (desktopName.IndexOfAny(new[] { '\\', '/', '\0' }) >= 0)
                throw new ArgumentException("desktopName must be a simple Win32 desktop name", "desktopName");

            IntPtr desktop = IntPtr.Zero;
            IntPtr standardInput = InvalidHandleValue;
            IntPtr standardOutput = InvalidHandleValue;
            IntPtr standardError = InvalidHandleValue;
            ProcessInformation process = new ProcessInformation();
            try
            {
                desktop = CreateDesktopW(desktopName, IntPtr.Zero, IntPtr.Zero, 0, DesktopAllAccess, IntPtr.Zero);
                if (desktop == IntPtr.Zero) ThrowLastWin32("CreateDesktop");

                var inheritable = new SecurityAttributes
                {
                    Length = Marshal.SizeOf(typeof(SecurityAttributes)),
                    SecurityDescriptor = IntPtr.Zero,
                    InheritHandle = true,
                };
                standardInput = CreateFileW(
                    "NUL",
                    GenericRead,
                    FileShareRead | FileShareWrite,
                    ref inheritable,
                    OpenExisting,
                    FileAttributeNormal,
                    IntPtr.Zero);
                if (standardInput == InvalidHandleValue) ThrowLastWin32("open NUL");

                standardOutput = OpenAppendFile(standardOutputPath, ref inheritable);
                standardError = OpenAppendFile(standardErrorPath, ref inheritable);

                var startup = new StartupInfo
                {
                    Size = Marshal.SizeOf(typeof(StartupInfo)),
                    Desktop = "winsta0\\" + desktopName,
                    Flags = StartfUseShowWindow | StartfUseStdHandles,
                    ShowWindow = SwHide,
                    StdInput = standardInput,
                    StdOutput = standardOutput,
                    StdError = standardError,
                };
                var command = new StringBuilder(Quote(applicationPath));
                if (!string.IsNullOrWhiteSpace(arguments)) command.Append(' ').Append(arguments);

                if (!CreateProcessW(
                    applicationPath,
                    command,
                    IntPtr.Zero,
                    IntPtr.Zero,
                    true,
                    CreateNewProcessGroup,
                    IntPtr.Zero,
                    workingDirectory,
                    ref startup,
                    out process))
                {
                    ThrowLastWin32("CreateProcess");
                }
                if (WaitForSingleObject(process.Process, 200) == WaitObject0)
                {
                    uint exitCode;
                    if (!GetExitCodeProcess(process.Process, out exitCode)) ThrowLastWin32("GetExitCodeProcess");
                    throw new InvalidOperationException(
                        "hidden desktop process exited during startup with code 0x" + exitCode.ToString("X8"));
                }
                return checked((int)process.ProcessId);
            }
            finally
            {
                if (process.Thread != IntPtr.Zero) CloseHandle(process.Thread);
                if (process.Process != IntPtr.Zero) CloseHandle(process.Process);
                CloseFile(standardError);
                CloseFile(standardOutput);
                CloseFile(standardInput);
                if (desktop != IntPtr.Zero) CloseDesktop(desktop);
            }
        }

        private static IntPtr OpenAppendFile(string path, ref SecurityAttributes securityAttributes)
        {
            IntPtr file = CreateFileW(
                path,
                GenericWrite,
                FileShareRead | FileShareWrite | FileShareDelete,
                ref securityAttributes,
                OpenAlways,
                FileAttributeNormal,
                IntPtr.Zero);
            if (file == InvalidHandleValue) ThrowLastWin32("open log file");
            long ignored;
            if (!SetFilePointerEx(file, 0, out ignored, FileEnd))
            {
                int error = Marshal.GetLastWin32Error();
                CloseHandle(file);
                throw new Win32Exception(error, "SetFilePointerEx failed");
            }
            return file;
        }

        private static void CloseFile(IntPtr handle)
        {
            if (handle != IntPtr.Zero && handle != InvalidHandleValue) CloseHandle(handle);
        }

        private static string Quote(string value)
        {
            return "\"" + value.Replace("\"", "\\\"") + "\"";
        }

        private static void Require(string value, string name)
        {
            if (string.IsNullOrWhiteSpace(value)) throw new ArgumentException(name + " is required", name);
        }

        private static void ThrowLastWin32(string operation)
        {
            throw new Win32Exception(Marshal.GetLastWin32Error(), operation + " failed");
        }
    }
}
