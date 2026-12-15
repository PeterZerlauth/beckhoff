// RouteDiscoHost starts the official Beckhoff AmsTcpIpRouter
// (TwinCAT.Ads.TcpRouter 7.0.453) with an explicit UDP discovery port, so
// the Go interop test can send AMS/UDP route-management services (AddRoute,
// DeleteRoute, ReadRoutes) to it and observe the answers.
//
// Empirical purpose: the managed router does not bind any UDP socket — it
// stores the configured discovery port but never listens on it — so no UDP
// discovery service gets an answer; route management over UDP belongs to the
// native TwinCAT router that XAE uses. The Go test pins that behavior.
//
// Usage: RouteDiscoHost <netId> <tcpPort> <loopbackPort> <udpPort>
// Prints ROUTER-READY once started, then runs until killed.

using System.Net;
using TwinCAT.Ads;
using TwinCAT.Ads.TcpRouter;

if (args.Length != 4)
{
    await Console.Error.WriteLineAsync("usage: RouteDiscoHost <netId> <tcpPort> <loopbackPort> <udpPort>");
    return 1;
}

var netId = new AmsNetId(args[0]);
int tcpPort = int.Parse(args[1]);
int loopbackPort = int.Parse(args[2]);
int udpPort = int.Parse(args[3]);

using var cts = new CancellationTokenSource();
Console.CancelKeyPress += (_, e) => { e.Cancel = true; cts.Cancel(); };

var router = new AmsTcpIpRouter(netId, tcpPort, IPAddress.Loopback, loopbackPort,
    (IPAddress[])null!, udpPort, null);

// StartAsync awaits the receive loops, so it never returns while the router
// is up: fire-and-forget and poll RouterStatus instead.
_ = Task.Run(async () =>
{
    try
    {
        await router.StartAsync(cts.Token);
    }
    catch (OperationCanceledException)
    {
    }
});

var deadline = DateTime.UtcNow.AddSeconds(15);
while (router.RouterStatus != RouterStatus.Started && DateTime.UtcNow < deadline)
{
    await Task.Delay(100, cts.Token);
}
if (router.RouterStatus != RouterStatus.Started)
{
    await Console.Error.WriteLineAsync($"router not started (status {router.RouterStatus})");
    return 1;
}

Console.Out.WriteLine("ROUTER-READY");
Console.Out.Flush();

await Task.Delay(Timeout.Infinite, cts.Token);
return 0;