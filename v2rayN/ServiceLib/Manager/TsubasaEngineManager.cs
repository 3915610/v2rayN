namespace ServiceLib.Manager;

public static class TsubasaEngineManager
{
    private sealed class Instance(int port)
    {
        public int Port { get; } = port;
        public string ConfigPath { get; } = Utils.GetBinConfigPath($"tsubasa-{Utils.GetGuid(false)}.json");
        public ProcessService? Proc;
        public bool IsMain;
    }

    private static readonly ConcurrentDictionary<string, Instance> Instances = new();
    private static readonly object PortLock = new();
    private static readonly SemaphoreSlim Gate = new(1, 1);

    private static Instance GetInstance(ProfileItem node)
    {
        lock (PortLock)
        {
            if (Instances.TryGetValue(node.IndexId, out var instance))
            {
                return instance;
            }

            var used = Instances.Values.Select(i => i.Port).ToHashSet();
            const int first = 19090;
            const int count = 65536 - first;
            for (var offset = 0; offset < count; offset++)
            {
                var port = Utils.GetFreePort(first + (used.Count + offset) % count);
                if (port > 0 && !used.Contains(port))
                {
                    return Instances[node.IndexId] = new Instance(port);
                }
            }
            throw new InvalidOperationException("No free Tsubasa SOCKS port.");
        }
    }

    public static int GetOrAllocatePort(ProfileItem node) => GetInstance(node).Port;

    public static async Task<string?> EnsureStartedAsync(ProfileItem node, bool isMain,
        Func<bool, string, Task>? updateFunc, Action<nint>? addProcessJob)
    {
        await Gate.WaitAsync();
        Instance? instance = null;
        var success = false;
        try
        {
            instance = GetInstance(node);
            if (instance.Proc is { HasExited: false })
            {
                instance.IsMain |= isMain;
                success = true;
                return null;
            }
            await StopInstanceAsync(instance);

            var info = CoreInfoManager.Instance.GetCoreInfo(ECoreType.tsubasa);
            var exe = CoreInfoManager.Instance.GetCoreExecFile(info, out _);
            if (string.IsNullOrEmpty(exe))
            {
                return $"Tsubasa engine not found: {Utils.GetBinPath(Utils.GetExeName("tsubasa-engine"), "tsubasa")}";
            }

            var host = node.Address;
            if (Utils.IsIpv6(host) && !host.StartsWith('['))
            {
                host = $"[{host}]";
            }
            var extra = node.GetProtocolExtra();
            var listen = $"127.0.0.1:{instance.Port}";
            var config = new
            {
                name = node.Remarks,
                servers = new[] { $"{host}:{node.Port}" },
                password = node.Password,
                fec = extra.TsubasaFec ?? false,
                obfs = extra.TsubasaObfs ?? false,
                paths = extra.TsubasaPaths ?? 1,
                portRange = extra.TsubasaPortRange ?? "",
                portHopSeconds = extra.TsubasaPortHopSeconds ?? 0,
                socksListen = listen,
                tunAddr = ""
            };
            var options = new FileStreamOptions { Mode = FileMode.CreateNew, Access = FileAccess.Write };
            if (!OperatingSystem.IsWindows())
            {
                options.UnixCreateMode = UnixFileMode.UserRead | UnixFileMode.UserWrite;
            }
            await using (var stream = new FileStream(instance.ConfigPath, options))
            {
                await JsonSerializer.SerializeAsync(stream, config);
            }

            var status = new TaskCompletionSource<string?>(TaskCreationOptions.RunContinuationsAsynchronously);
            string Safe(string text) => !string.IsNullOrEmpty(node.Password) && text.Contains(node.Password)
                ? "[redacted]" : text;
            void OnLine(string line)
            {
                if (line.StartsWith("TSUBASA_READY", StringComparison.Ordinal))
                {
                    status.TrySetResult(null);
                }
                else if (line.StartsWith("TSUBASA_ERROR ", StringComparison.Ordinal))
                {
                    status.TrySetResult(Safe(line));
                }
            }

            var proc = instance.Proc = new ProcessService(exe, $"-config {instance.ConfigPath.AppendQuotes()}",
                Utils.GetBinConfigPath(), true, false, null,
                (notify, text) => updateFunc?.Invoke(notify, Safe(text)) ?? Task.CompletedTask, OnLine);
            await proc.StartAsync();
            if (!proc.HasExited)
            {
                addProcessJob?.Invoke(proc.Handle);
            }
            using var cancel = new CancellationTokenSource();
            try
            {
                var exit = proc.WaitForExitAsync(cancel.Token);
                await Task.WhenAny(status.Task, exit).WaitAsync(TimeSpan.FromSeconds(15));
                if (status.Task.IsCompletedSuccessfully && await status.Task is { } error)
                {
                    return error;
                }
                if (proc.HasExited || !status.Task.IsCompletedSuccessfully)
                {
                    return "Tsubasa engine exited during startup.";
                }
            }
            finally { cancel.Cancel(); }

            instance.IsMain = isMain;
            success = true;
            return null;
        }
        catch (TimeoutException) { return "Tsubasa engine readiness timed out after 15 seconds."; }
        catch (Exception ex) { return $"Tsubasa engine startup failed ({ex.GetType().Name})."; }
        finally
        {
            try
            {
                if (!success && instance != null)
                {
                    await StopInstanceAsync(instance);
                }
            }
            finally { Gate.Release(); }
        }
    }

    // Keep the port reservation but remove the credential file on every stop.
    private static async Task StopInstanceAsync(Instance instance)
    {
        var proc = instance.Proc;
        instance.Proc = null;
        instance.IsMain = false;
        if (proc != null)
        {
            try { await proc.StopAsync(); }
            catch (InvalidOperationException) { } // StartAsync may not have created a process.
            finally { proc.Dispose(); }
        }
        try { File.Delete(instance.ConfigPath); }
        catch (IOException ex) { Logging.SaveLog(nameof(TsubasaEngineManager), ex); }
        catch (UnauthorizedAccessException ex) { Logging.SaveLog(nameof(TsubasaEngineManager), ex); }
    }

    public static async Task StopAsync(string indexId, bool onlyIfNotMain)
    {
        await Gate.WaitAsync();
        try
        {
            if (Instances.TryGetValue(indexId, out var instance) && !(onlyIfNotMain && instance.IsMain))
                await StopInstanceAsync(instance);
        }
        finally { Gate.Release(); }
    }

    private static async Task StopMatchingAsync(bool mainOnly)
    {
        await Gate.WaitAsync();
        try
        {
            foreach (var instance in Instances.Values.Where(i => !mainOnly || i.IsMain))
                await StopInstanceAsync(instance);
        }
        finally { Gate.Release(); }
    }

    public static Task StopMainAsync() => StopMatchingAsync(true);
    public static Task StopAllAsync() => StopMatchingAsync(false);
}
