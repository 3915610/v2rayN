namespace ServiceLib.Handler.Fmt;

public class TsubasaFmt
{
    private const string Prefix = "tsubasa://import/v1/";

    private sealed record Share(int? v, string? name, string[]? servers, string? password,
        bool? fec, bool? obfs, int? paths, string? portRange, int? portHopSeconds);

    public static ProfileItem? Resolve(string result, out string msg)
    {
        msg = ResUI.ConfigurationFormatIncorrect;
        var text = result.TrimEx();
        if (string.IsNullOrEmpty(text) || !text.StartsWith(Prefix, StringComparison.OrdinalIgnoreCase))
        {
            return null;
        }

        try
        {
            var payload = Regex.Replace(text[Prefix.Length..], @"\s+", string.Empty)
                .Replace('-', '+').Replace('_', '/');
            payload += new string('=', (4 - payload.Length % 4) % 4);
            var share = JsonSerializer.Deserialize<Share>(Convert.FromBase64String(payload));
            if (share?.servers is not { Length: > 0 } servers || string.IsNullOrWhiteSpace(servers[0])
                || string.IsNullOrWhiteSpace(share.password))
            {
                return null;
            }

            var endpoint = Regex.Match(servers[0].Trim(),
                @"\A(?:\[(?<host>[^\[\]\s]+)\]|(?<host>[^:\[\]\s]+)):(?<range>(?<first>[0-9]{1,5})(?:-(?<last>[0-9]{1,5}))?)\z");
            if (!endpoint.Success || !int.TryParse(endpoint.Groups["first"].Value, out var port)
                || port is < 1 or > 65535)
            {
                return null;
            }

            var range = share.portRange;
            if (endpoint.Groups["last"].Success)
            {
                var last = int.Parse(endpoint.Groups["last"].Value);
                if (last <= port || last > 65535)
                {
                    return null;
                }
                if (string.IsNullOrEmpty(range))
                {
                    range = endpoint.Groups["range"].Value;
                }
            }

            var address = endpoint.Groups["host"].Value;
            ProfileItem item = new()
            {
                ConfigType = EConfigType.Tsubasa,
                Address = address,
                Port = port,
                Password = share.password,
                Remarks = string.IsNullOrWhiteSpace(share.name) ? address : share.name,
                Network = string.Empty,
                StreamSecurity = string.Empty,
            };
            item.SetProtocolExtra(item.GetProtocolExtra() with
            {
                TsubasaFec = share.fec,
                TsubasaObfs = share.obfs,
                TsubasaPaths = share.paths,
                TsubasaPortRange = range,
                TsubasaPortHopSeconds = share.portHopSeconds,
            });
            msg = string.Empty;
            return item;
        }
        catch (Exception ex) when (ex is JsonException or FormatException)
        {
            return null;
        }
    }

    public static string? ToUri(ProfileItem item)
    {
        var host = item.Address;
        if (host.Contains(':') && !host.StartsWith('['))
        {
            host = $"[{host}]";
        }
        var extra = item.GetProtocolExtra();
        var share = new Share(1, item.Remarks, [$"{host}:{item.Port}"], item.Password,
            extra.TsubasaFec ?? false, extra.TsubasaObfs ?? false, extra.TsubasaPaths ?? 1,
            extra.TsubasaPortRange ?? string.Empty, extra.TsubasaPortHopSeconds ?? 0);
        return Prefix + Convert.ToBase64String(JsonSerializer.SerializeToUtf8Bytes(share))
            .TrimEnd('=').Replace('+', '-').Replace('/', '_');
    }
}
