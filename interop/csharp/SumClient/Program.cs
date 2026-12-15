// SumClient is the official-client side of the sum-command interop check:
// it connects to a Go server through the local router, resolves the fixture
// symbols' handles and reads/writes them in single batch requests with the
// official sum commands (ADSIGRP_SUMUP_READ / ADSIGRP_SUMUP_WRITE). The Go
// test asserts the printed result lines.
//
// Usage: SumClient <netId> <amsPort>
// Fixture: MAIN.nValue (INT, 2 bytes, init 77), MAIN.nCounter (UDINT, 4
// bytes, init 0). The batch write sets 0x1234 and 0xDEADBEEF.
//
// Exit codes: 0 on success, 1 on usage/setup errors, 2 on protocol failure.
using System.Buffers.Binary;
using TwinCAT.Ads;
using TwinCAT.Ads.SumCommand;

if (args.Length < 2)
{
	await Console.Error.WriteLineAsync("usage: SumClient <netId> <amsPort>");
	return 1;
}

using var client = new AdsClient();
client.Connect(args[0], ushort.Parse(args[1]));

// The fixture symbols.
var valueHandle = client.CreateVariableHandle("MAIN.nValue");
var counterHandle = client.CreateVariableHandle("MAIN.nCounter");

// 0xF005 = ADSIGRP_SYM_VALBYHND: the entry index group of handle access.
const uint valByHandle = 0xF005;

// Batch read: both symbols in one request.
var readCmd = SumRead.Create(client)
	.AddEntry(valByHandle, valueHandle, 2)
	.AddEntry(valByHandle, counterHandle, 4)
	.Build();
var read = readCmd.ReadRaw();
if (read.ErrorCode != AdsErrorCode.NoError || !readCmd.ExecutedAsSum)
{
	Console.WriteLine($"SUMREAD-FAIL {(uint)read.ErrorCode} sum={readCmd.ExecutedAsSum} subs=[{string.Join(",", (read.SubErrors ?? []).Select(e => (uint)e))}]");
	return 2;
}
Console.WriteLine($"SUMREAD {(uint)read.ErrorCode} {BinaryPrimitives.ReadUInt16LittleEndian(read.ReadBlocks[0].Span)} {BinaryPrimitives.ReadUInt32LittleEndian(read.ReadBlocks[1].Span)}");
Console.Out.Flush();

// Batch write: 0x1234 and 0xDEADBEEF in one request.
var writeCmd = SumWrite.Create(client)
	.AddEntry(valByHandle, valueHandle, new byte[] { 0x34, 0x12 })
	.AddEntry(valByHandle, counterHandle, new byte[] { 0xEF, 0xBE, 0xAD, 0xDE })
	.Build();
var write = writeCmd.WriteRaw();
if (write.ErrorCode != AdsErrorCode.NoError || !writeCmd.ExecutedAsSum)
{
	Console.WriteLine($"SUMWRITE-FAIL {(uint)write.ErrorCode} sum={writeCmd.ExecutedAsSum} subs=[{string.Join(",", (write.SubErrors ?? []).Select(e => (uint)e))}]");
	return 2;
}
Console.WriteLine($"SUMWRITE {(uint)write.ErrorCode}");
Console.Out.Flush();

// Batch read again: the written values must come back.
var read2Cmd = SumRead.Create(client)
	.AddEntry(valByHandle, valueHandle, 2)
	.AddEntry(valByHandle, counterHandle, 4)
	.Build();
var read2 = read2Cmd.ReadRaw();
if (read2.ErrorCode != AdsErrorCode.NoError || !read2Cmd.ExecutedAsSum)
{
	Console.WriteLine($"SUMREAD2-FAIL {(uint)read2.ErrorCode} sum={read2Cmd.ExecutedAsSum} subs=[{string.Join(",", (read2.SubErrors ?? []).Select(e => (uint)e))}]");
	return 2;
}
var v0 = BinaryPrimitives.ReadUInt16LittleEndian(read2.ReadBlocks[0].Span);
var v1 = BinaryPrimitives.ReadUInt32LittleEndian(read2.ReadBlocks[1].Span);
Console.WriteLine($"SUMREAD2 {(uint)read2.ErrorCode} {v0} {v1}");
if (v0 != 0x1234 || v1 != 0xDEADBEEF)
{
	Console.WriteLine($"SUMREAD2-MISMATCH {v0} {v1}");
	return 2;
}

client.DeleteVariableHandle(valueHandle);
client.DeleteVariableHandle(counterHandle);
Console.WriteLine("DONE");
return 0;