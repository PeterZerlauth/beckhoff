// StateClient is the official-client side of the state-change interop check:
// it connects to a Go server through the local router and subscribes to the
// AdsStateChanged event. The first subscription makes the client register a
// device notification on the reserved device-state group
// (ADSIGRP_DEVICE_DATA); the Go test then changes the server state and the
// host prints the StateInfo it was pushed.
//
// Usage: StateClient <netId> <amsPort> <expectedAdsState> [expectedDeviceState]
// Exit codes: 0 on success, 1 on usage/setup errors, 2 on protocol failure.
using System.Threading.Channels;
using TwinCAT.Ads;

if (args.Length < 3)
{
	await Console.Error.WriteLineAsync("usage: StateClient <netId> <amsPort> <expectedAdsState> [expectedDeviceState]");
	return 1;
}

using var client = new AdsClient();
client.Connect(args[0], ushort.Parse(args[1]));

var expectedAds = uint.Parse(args[2]);
var expectedDevice = args.Length > 3 ? uint.Parse(args[3]) : 0u;

// Collect pushed state changes; ignoring events that do not match the
// expected state keeps the check robust against unrelated notifications.
var states = Channel.CreateUnbounded<StateInfo>();
client.AdsStateChanged += (s, e) => states.Writer.TryWrite(e.State);

// From here on the server's state notification is registered; the Go test
// may change the state.
Console.WriteLine("SUBSCRIBED");
Console.Out.Flush();

using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(30));
try
{
	while (await states.Reader.WaitToReadAsync(timeout.Token))
	{
		while (states.Reader.TryRead(out var info))
		{
			if ((uint)info.AdsState == expectedAds && (uint)(ushort)info.DeviceState == expectedDevice)
			{
				Console.WriteLine($"STATE {expectedAds} {expectedDevice}");
				return 0;
			}
		}
	}
}
catch (OperationCanceledException)
{
	// Timeout expired.
}
Console.WriteLine("TIMEOUT");
return 2;