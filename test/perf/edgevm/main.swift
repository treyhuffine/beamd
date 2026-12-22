// edgevm boots two throwaway Linux VMs on macOS, joined by a private virtual
// cable and connected to nothing else:
//
//   10.77.0.2  the edge, sized like the hosted server (2 CPUs, 4 GiB)
//   10.77.0.1  the load: clients, visitors, local apps and a fake web app
//
//   edgevm <kernel> <root image> <shared directory>
//
// EDGE_CPUS, EDGE_MIB, LOAD_CPUS and LOAD_MIB change the sizes. Both VMs run
// test/perf/edgehost as init. The load VM runs one test and powers off, which
// ends this process. scripts/perf-edge.sh builds, signs and runs it.
import Foundation
import Virtualization

func fail(_ message: String) -> Never {
    FileHandle.standardError.write(Data("edgevm: \(message)\n".utf8))
    exit(1)
}

let args = CommandLine.arguments
if args.count != 4 { fail("usage: edgevm <kernel> <root image> <shared directory>") }

func setting(_ name: String, _ fallback: Int) -> Int {
    ProcessInfo.processInfo.environment[name].flatMap(Int.init) ?? fallback
}

// The cable: each end carries one Ethernet frame per datagram.
var ends: [Int32] = [0, 0]
if socketpair(AF_UNIX, SOCK_DGRAM, 0, &ends) != 0 { fail("socketpair: \(errno)") }
for end in ends {
    var send = 2 << 20, receive = 8 << 20
    setsockopt(end, SOL_SOCKET, SO_SNDBUF, &send, socklen_t(MemoryLayout<Int>.size))
    setsockopt(end, SOL_SOCKET, SO_RCVBUF, &receive, socklen_t(MemoryLayout<Int>.size))
}

func machine(role: String, address: String, cable: Int32, cpus: Int, mib: Int) throws -> VZVirtualMachine {
    let config = VZVirtualMachineConfiguration()
    config.cpuCount = cpus
    config.memorySize = UInt64(mib) << 20

    let boot = VZLinuxBootLoader(kernelURL: URL(fileURLWithPath: args[1]))
    // The kernel hands settings it doesn't know, like PERF_ROLE, to init.
    boot.commandLine = "console=hvc0 root=/dev/vda rootfstype=vfat ro init=/init quiet "
        + "ip=\(address):::255.255.255.0::eth0:off PERF_ROLE=\(role)"
    config.bootLoader = boot

    let root = try VZDiskImageStorageDeviceAttachment(url: URL(fileURLWithPath: args[2]), readOnly: true)
    config.storageDevices = [VZVirtioBlockDeviceConfiguration(attachment: root)]

    let share = VZVirtioFileSystemDeviceConfiguration(tag: "perf")
    share.share = VZSingleDirectoryShare(
        directory: VZSharedDirectory(url: URL(fileURLWithPath: args[3]), readOnly: false))
    config.directorySharingDevices = [share]

    let network = VZVirtioNetworkDeviceConfiguration()
    network.attachment = VZFileHandleNetworkDeviceAttachment(
        fileHandle: FileHandle(fileDescriptor: cable, closeOnDealloc: false))
    config.networkDevices = [network]

    let console = VZVirtioConsoleDeviceSerialPortConfiguration()
    console.attachment = VZFileHandleSerialPortAttachment(
        fileHandleForReading: nil, fileHandleForWriting: FileHandle.standardOutput)
    config.serialPorts = [console]
    config.entropyDevices = [VZVirtioEntropyDeviceConfiguration()]
    try config.validate()
    return VZVirtualMachine(configuration: config)
}

final class Delegate: NSObject, VZVirtualMachineDelegate {
    func guestDidStop(_ vm: VZVirtualMachine) { exit(0) }
    func virtualMachine(_ vm: VZVirtualMachine, didStopWithError error: Error) { fail("stopped: \(error)") }
}

let delegate = Delegate()
do {
    let machines = [
        try machine(role: "edge", address: "10.77.0.2", cable: ends[0],
                    cpus: setting("EDGE_CPUS", 2), mib: setting("EDGE_MIB", 4096)),
        try machine(role: "load", address: "10.77.0.1", cable: ends[1],
                    cpus: setting("LOAD_CPUS", 6), mib: setting("LOAD_MIB", 6144)),
    ]
    for vm in machines {
        vm.delegate = delegate
        vm.start { if case .failure(let error) = $0 { fail("start: \(error)") } }
    }
    withExtendedLifetime(machines) { RunLoop.main.run() }
} catch {
    fail("\(error)")
}
