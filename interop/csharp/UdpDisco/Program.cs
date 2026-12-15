// UdpDisco is an interop host for the AMS/UDP discovery codec: it listens
// on a UDP port, parses one ServerInfo request and prints what it parsed,
// then answers with a response built from the official
// UdpDiscoveryTagFactory. The header layout follows the official native
// struct sizes (cookie 4, invoke id 4, service/response word 4, address 8,
// tag count 4, then {u16 tag id, u16 tag length, payload} tags); the Go
// test drives it to check the codec in both directions.
//
// Usage: UdpDisco <udp-port>
// Prints READY once listening, then the parsed request fields, then DONE.

using System.Net;
using System.Net.Sockets;
using TwinCAT.Ads;
using TwinCAT.Ads.Native;
using TwinCAT.TypeSystem;

if (args.Length != 1 || !int.TryParse(args[0], out int port))
{
    Console.Error.WriteLine("usage: UdpDisco <udp-port>");
    return 1;
}

using var listener = new UdpClient(new IPEndPoint(IPAddress.Loopback, port));
Console.Out.WriteLine("READY");
Console.Out.Flush();

IPEndPoint sender = new(IPAddress.Any, 0);
byte[] data = listener.Receive(ref sender);

// --- Parse the request header (official native layout) ---
uint cookie = BitConverter.ToUInt32(data, 0);
int invokeId = BitConverter.ToInt32(data, 4);
uint svc = BitConverter.ToUInt32(data, 8);
int serviceId = (int)(svc & 0x7FFFFFFF);
bool isResponse = (svc & 0x80000000) != 0;
var addressNetId = new AmsNetId(data[12..18]);
ushort addressPort = BitConverter.ToUInt16(data, 18);
int tagCount = BitConverter.ToInt32(data, 20);

Console.Out.WriteLine($"COOKIE={cookie:X8}");
Console.Out.WriteLine($"INVOKEID={invokeId}");
Console.Out.WriteLine($"SERVICE={serviceId}");
Console.Out.WriteLine($"RESPONSE={isResponse.ToString().ToLowerInvariant()}");
Console.Out.WriteLine($"NETID={addressNetId}");
Console.Out.WriteLine($"ADDRESSPORT={addressPort}");
Console.Out.WriteLine($"TAGCOUNT={tagCount}");

int pos = 24;
for (int i = 0; i < tagCount && pos + 4 <= data.Length; i++)
{
    ushort tagId = BitConverter.ToUInt16(data, pos);
    ushort tagLen = BitConverter.ToUInt16(data, pos + 2);
    if (pos + 4 + tagLen > data.Length)
    {
        break;
    }
    byte[] payload = data[(pos + 4)..(pos + 4 + tagLen)];
    pos += 4 + tagLen;

    Console.Out.WriteLine($"TAG={tagId}:{Convert.ToHexString(payload)}");
    switch ((UdpDiscoveryTagID)tagId)
    {
        case UdpDiscoveryTagID.ComputerName:
        case UdpDiscoveryTagID.Description:
        case UdpDiscoveryTagID.RouteName:
        case UdpDiscoveryTagID.FQDNName:
            // Official string decoding (UTF-8, NUL-terminated).
            StringMarshaler.Default.Unmarshal(payload, out string text);
            Console.Out.WriteLine($"TEXT={text}");
            break;
        case UdpDiscoveryTagID.NetId:
            Console.Out.WriteLine($"NETIDTAG={new AmsNetId(payload)}");
            break;
        case UdpDiscoveryTagID.TcVersion:
            Console.Out.WriteLine($"TAGVERSION={Convert.ToHexString(payload)}");
            break;
    }
}
Console.Out.Flush();

// --- Answer with official tags ---
var responseNetId = new AmsNetId("10.9.8.7.1.1");
UdpDiscoveryTag[] tags =
{
    UdpDiscoveryTagFactory.CreateResult(AdsErrorCode.NoError),
    UdpDiscoveryTagFactory.CreateNetId(responseNetId),
    UdpDiscoveryTagFactory.CreateRouteName("UdpDiscoHost"),
    UdpDiscoveryTagFactory.CreateTcVersion(new Version(3, 1, 4024)),
};

using var outStream = new MemoryStream();
outStream.Write(BitConverter.GetBytes(0x71146603u)); // magic cookie
outStream.Write(BitConverter.GetBytes(invokeId));
outStream.Write(BitConverter.GetBytes((uint)(serviceId | 0x80000000))); // response bit set
outStream.Write(responseNetId.ToBytes()); // 6 NetId bytes
outStream.Write(BitConverter.GetBytes((ushort)48898)); // router TCP port
outStream.Write(BitConverter.GetBytes(tags.Length));
foreach (UdpDiscoveryTag tag in tags)
{
    outStream.Write(BitConverter.GetBytes((ushort)tag.tagId));
    outStream.Write(BitConverter.GetBytes((ushort)tag.tagLen));
    outStream.Write(tag.tag!, 0, tag.tag.Length);
}

byte[] response = outStream.ToArray();
listener.Send(response, response.Length, sender);
Console.Out.WriteLine("DONE");
return 0;