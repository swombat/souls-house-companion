package winres

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"sort"
)

const (
	rtIcon      = 3
	rtGroupIcon = 14
	rtManifest  = 24
	langEnUS    = 0x0409

	machineAMD64 = 0x8664
	machineARM64 = 0xAA64

	relAMD64Addr32NB = 3
	relARM64Addr32NB = 2
)

// DefaultManifest returns a Windows 10/11 application manifest with asInvoker
// (no UAC elevation), Common Controls v6, and declarative Per-Monitor v2 DPI.
func DefaultManifest(appName, description string) []byte {
	return []byte(fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <assemblyIdentity version="1.0.0.0" processorArchitecture="*" name="%s" type="win32"/>
  <description>%s</description>
  <trustInfo xmlns="urn:schemas-microsoft-com:asm.v3">
    <security>
      <requestedPrivileges>
        <requestedExecutionLevel level="asInvoker" uiAccess="false"/>
      </requestedPrivileges>
    </security>
  </trustInfo>
  <dependency>
    <dependentAssembly>
      <assemblyIdentity type="win32" name="Microsoft.Windows.Common-Controls" version="6.0.0.0" processorArchitecture="*" publicKeyToken="6595b64144ccf1df" language="*"/>
    </dependentAssembly>
  </dependency>
  <compatibility xmlns="urn:schemas-microsoft-com:compatibility.v1">
    <application>
      <!-- Windows 10 and Windows 11 -->
      <supportedOS Id="{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}"/>
      <!-- Windows 8.1 -->
      <supportedOS Id="{1f676c76-80e1-4239-95bb-83d0f6d0da78}"/>
      <!-- Windows 8 -->
      <supportedOS Id="{4a2f28e3-53b9-4441-ba9c-d69d4a4a6e38}"/>
    </application>
  </compatibility>
  <application xmlns="urn:schemas-microsoft-com:asm.v3">
    <windowsSettings>
      <dpiAware xmlns="http://schemas.microsoft.com/SMI/2005/WindowsSettings">true/pm</dpiAware>
      <dpiAwareness xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">PerMonitorV2</dpiAwareness>
      <longPathAware xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">true</longPathAware>
    </windowsSettings>
  </application>
</assembly>
`, appName, description))
}

type rsrcItem struct {
	resType uint32
	resID   uint32
	langID  uint32
	data    []byte
}

// parseICO unpacks an ICO file into RT_ICON entries and an RT_GROUP_ICON directory.
func parseICO(ico []byte) (groupData []byte, icons [][]byte, err error) {
	if len(ico) < 6 {
		return nil, nil, errors.New("winres: ico too short")
	}
	reserved := binary.LittleEndian.Uint16(ico[0:2])
	kind := binary.LittleEndian.Uint16(ico[2:4])
	count := int(binary.LittleEndian.Uint16(ico[4:6]))
	if reserved != 0 || kind != 1 || count == 0 || len(ico) < 6+count*16 {
		return nil, nil, errors.New("winres: invalid ico header")
	}
	var grp bytes.Buffer
	_ = binary.Write(&grp, binary.LittleEndian, uint16(0))
	_ = binary.Write(&grp, binary.LittleEndian, uint16(1))
	_ = binary.Write(&grp, binary.LittleEndian, uint16(count))

	icons = make([][]byte, 0, count)
	for i := 0; i < count; i++ {
		ent := ico[6+i*16 : 6+(i+1)*16]
		size := binary.LittleEndian.Uint32(ent[8:12])
		off := binary.LittleEndian.Uint32(ent[12:16])
		if uint64(off)+uint64(size) > uint64(len(ico)) || size == 0 {
			return nil, nil, errors.New("winres: ico image out of bounds")
		}
		icons = append(icons, ico[off:off+size])
		// GRPICONDIRENTRY is 14 bytes: first 12 bytes of ICONDIRENTRY + uint16 icon ID.
		grp.Write(ent[0:12])
		_ = binary.Write(&grp, binary.LittleEndian, uint16(i+1))
	}
	return grp.Bytes(), icons, nil
}

// BuildCOFF produces a Windows COFF (.syso) object file containing a .rsrc
// section with RT_MANIFEST (ID 1) and optional RT_GROUP_ICON / RT_ICON entries.
// arch must be "amd64" or "arm64".
func BuildCOFF(arch string, manifest []byte, ico []byte) ([]byte, error) {
	var machine, relType uint16
	switch arch {
	case "amd64":
		machine = machineAMD64
		relType = relAMD64Addr32NB
	case "arm64":
		machine = machineARM64
		relType = relARM64Addr32NB
	default:
		return nil, fmt.Errorf("winres: unsupported arch %q", arch)
	}

	var items []rsrcItem
	if len(ico) > 0 {
		grp, icons, err := parseICO(ico)
		if err != nil {
			return nil, err
		}
		for i, img := range icons {
			items = append(items, rsrcItem{resType: rtIcon, resID: uint32(i + 1), langID: langEnUS, data: img})
		}
		items = append(items, rsrcItem{resType: rtGroupIcon, resID: 1, langID: langEnUS, data: grp})
	}
	if len(manifest) > 0 {
		items = append(items, rsrcItem{resType: rtManifest, resID: 1, langID: langEnUS, data: manifest})
	}
	if len(items) == 0 {
		return nil, errors.New("winres: at least one resource required")
	}

	rsrcData, relocOffsets := buildRsrcSection(items)

	// COFF layout:
	// - File header: 20 bytes
	// - Section header (.rsrc): 40 bytes
	// - .rsrc raw data (padded to 4-byte boundary)
	// - Relocations: len(relocOffsets) * 10 bytes
	// - Symbol table: 1 symbol (.rsrc section symbol) = 18 bytes
	// - String table: 4 bytes (length = 4)
	const (
		fileHdrSize = 20
		secHdrSize  = 40
		relocSize   = 10
		symSize     = 18
	)
	for len(rsrcData)%4 != 0 {
		rsrcData = append(rsrcData, 0)
	}
	rawPtr := uint32(fileHdrSize + secHdrSize)
	relocPtr := rawPtr + uint32(len(rsrcData))
	symPtr := relocPtr + uint32(len(relocOffsets)*relocSize)

	var out bytes.Buffer
	// IMAGE_FILE_HEADER (20 bytes)
	_ = binary.Write(&out, binary.LittleEndian, machine)
	_ = binary.Write(&out, binary.LittleEndian, uint16(1)) // NumberOfSections
	_ = binary.Write(&out, binary.LittleEndian, uint32(0)) // TimeDateStamp
	_ = binary.Write(&out, binary.LittleEndian, symPtr)    // PointerToSymbolTable
	_ = binary.Write(&out, binary.LittleEndian, uint32(1)) // NumberOfSymbols
	_ = binary.Write(&out, binary.LittleEndian, uint16(0)) // SizeOfOptionalHeader
	_ = binary.Write(&out, binary.LittleEndian, uint16(0)) // Characteristics

	// IMAGE_SECTION_HEADER (.rsrc, 40 bytes)
	var secName [8]byte
	copy(secName[:], ".rsrc")
	out.Write(secName[:])
	_ = binary.Write(&out, binary.LittleEndian, uint32(0))                 // VirtualSize
	_ = binary.Write(&out, binary.LittleEndian, uint32(0))                 // VirtualAddress
	_ = binary.Write(&out, binary.LittleEndian, uint32(len(rsrcData)))     // SizeOfRawData
	_ = binary.Write(&out, binary.LittleEndian, rawPtr)                    // PointerToRawData
	_ = binary.Write(&out, binary.LittleEndian, relocPtr)                  // PointerToRelocations
	_ = binary.Write(&out, binary.LittleEndian, uint32(0))                 // PointerToLinenumbers
	_ = binary.Write(&out, binary.LittleEndian, uint16(len(relocOffsets))) // NumberOfRelocations
	_ = binary.Write(&out, binary.LittleEndian, uint16(0))                 // NumberOfLinenumbers
	_ = binary.Write(&out, binary.LittleEndian, uint32(0x40000040))        // CNT_INITIALIZED_DATA | MEM_READ

	// Section raw data
	out.Write(rsrcData)

	// Relocations
	for _, off := range relocOffsets {
		_ = binary.Write(&out, binary.LittleEndian, off)       // VirtualAddress (offset within .rsrc)
		_ = binary.Write(&out, binary.LittleEndian, uint32(0)) // SymbolTableIndex (.rsrc symbol)
		_ = binary.Write(&out, binary.LittleEndian, relType)   // Type (ADDR32NB)
	}

	// Symbol table: 1 section symbol for ".rsrc" (18 bytes)
	out.Write(secName[:])
	_ = binary.Write(&out, binary.LittleEndian, uint32(0)) // Value
	_ = binary.Write(&out, binary.LittleEndian, int16(1))  // SectionNumber (1-based)
	_ = binary.Write(&out, binary.LittleEndian, uint16(0)) // Type
	out.WriteByte(3)                                       // StorageClass = IMAGE_SYM_CLASS_STATIC
	out.WriteByte(0)                                       // NumberOfAuxSymbols

	// String table (empty: 4-byte size = 4)
	_ = binary.Write(&out, binary.LittleEndian, uint32(4))
	return out.Bytes(), nil
}

// buildRsrcSection constructs a 3-level Win32 resource directory tree
// (Type -> ID -> Lang -> DataEntry -> Payload) and returns the section bytes
// plus the offsets of each DataEntry.OffsetToData field needing an RVA relocation.
func buildRsrcSection(items []rsrcItem) ([]byte, []uint32) {
	// Group items: type -> id -> []item
	typeMap := map[uint32]map[uint32][]rsrcItem{}
	for _, it := range items {
		if typeMap[it.resType] == nil {
			typeMap[it.resType] = map[uint32][]rsrcItem{}
		}
		typeMap[it.resType][it.resID] = append(typeMap[it.resType][it.resID], it)
	}
	types := make([]uint32, 0, len(typeMap))
	for t := range typeMap {
		types = append(types, t)
	}
	sort.Slice(types, func(i, j int) bool { return types[i] < types[j] })

	// Pass 1: compute directory sizes and offsets.
	// Directory header = 16 bytes, each entry = 8 bytes.
	dirSize := func(n int) uint32 { return uint32(16 + n*8) }

	rootOff := uint32(0)
	cursor := rootOff + dirSize(len(types))

	typeDirOff := map[uint32]uint32{}
	typeIDs := map[uint32][]uint32{}
	for _, t := range types {
		ids := make([]uint32, 0, len(typeMap[t]))
		for id := range typeMap[t] {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		typeIDs[t] = ids
		typeDirOff[t] = cursor
		cursor += dirSize(len(ids))
	}

	type idKey struct{ t, id uint32 }
	langDirOff := map[idKey]uint32{}
	for _, t := range types {
		for _, id := range typeIDs[t] {
			langs := typeMap[t][id]
			sort.Slice(langs, func(i, j int) bool { return langs[i].langID < langs[j].langID })
			typeMap[t][id] = langs
			langDirOff[idKey{t, id}] = cursor
			cursor += dirSize(len(langs))
		}
	}

	// DataEntry table: 16 bytes per item.
	type itemKey struct{ t, id, lang uint32 }
	dataEntryOff := map[itemKey]uint32{}
	var ordered []rsrcItem
	for _, t := range types {
		for _, id := range typeIDs[t] {
			for _, it := range typeMap[t][id] {
				dataEntryOff[itemKey{t, id, it.langID}] = cursor
				cursor += 16
				ordered = append(ordered, it)
			}
		}
	}

	// Payloads (4-byte aligned).
	payloadOff := map[itemKey]uint32{}
	for _, it := range ordered {
		for cursor%4 != 0 {
			cursor++
		}
		payloadOff[itemKey{it.resType, it.resID, it.langID}] = cursor
		cursor += uint32(len(it.data))
	}

	var buf bytes.Buffer
	writeDirHdr := func(n int) {
		_ = binary.Write(&buf, binary.LittleEndian, uint32(0)) // Characteristics
		_ = binary.Write(&buf, binary.LittleEndian, uint32(0)) // TimeDateStamp
		_ = binary.Write(&buf, binary.LittleEndian, uint16(0)) // MajorVersion
		_ = binary.Write(&buf, binary.LittleEndian, uint16(0)) // MinorVersion
		_ = binary.Write(&buf, binary.LittleEndian, uint16(0)) // NumberOfNamedEntries
		_ = binary.Write(&buf, binary.LittleEndian, uint16(n)) // NumberOfIdEntries
	}

	// Level 1: Root directory (types)
	writeDirHdr(len(types))
	for _, t := range types {
		_ = binary.Write(&buf, binary.LittleEndian, t)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(0x80000000)|typeDirOff[t])
	}
	// Level 2: Type directories (IDs)
	for _, t := range types {
		ids := typeIDs[t]
		writeDirHdr(len(ids))
		for _, id := range ids {
			_ = binary.Write(&buf, binary.LittleEndian, id)
			_ = binary.Write(&buf, binary.LittleEndian, uint32(0x80000000)|langDirOff[idKey{t, id}])
		}
	}
	// Level 3: Lang directories (languages -> data entries)
	for _, t := range types {
		for _, id := range typeIDs[t] {
			langs := typeMap[t][id]
			writeDirHdr(len(langs))
			for _, it := range langs {
				_ = binary.Write(&buf, binary.LittleEndian, it.langID)
				_ = binary.Write(&buf, binary.LittleEndian, dataEntryOff[itemKey{t, id, it.langID}])
			}
		}
	}
	// Data entries
	var relocOffsets []uint32
	for _, it := range ordered {
		k := itemKey{it.resType, it.resID, it.langID}
		relocOffsets = append(relocOffsets, uint32(buf.Len()))
		_ = binary.Write(&buf, binary.LittleEndian, payloadOff[k])        // OffsetToData (relocated via ADDR32NB)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(it.data))) // Size
		_ = binary.Write(&buf, binary.LittleEndian, uint32(0))            // CodePage
		_ = binary.Write(&buf, binary.LittleEndian, uint32(0))            // Reserved
	}
	// Payloads
	for _, it := range ordered {
		for buf.Len()%4 != 0 {
			buf.WriteByte(0)
		}
		buf.Write(it.data)
	}
	return buf.Bytes(), relocOffsets
}
