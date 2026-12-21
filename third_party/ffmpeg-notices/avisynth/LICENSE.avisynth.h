// Avisynth v2.5.  Copyright 2002 Ben Rudiak-Gould et al.
// Avisynth v2.6.  Copyright 2006 Klaus Post.
// Avisynth v2.6.  Copyright 2009 Ian Brabham.
// Avisynth+ project
// 20160613: new 16 bit planar pixel_type constants go live!
// 20160725: pixel_type constants 10-12-14 bit + planar RGB + BRG48/64
// 20161005: Fallback of VideoInfo functions to defaults if no function exists
// 20170117: global variables for VfW output OPT_xxxx
// 20170310: new MT mode: MT_SPECIAL_MT
// 20171103: (test with SIZETMOD define: Videoframe offsets to size_t, may affect x64)
// 20171207: C++ Standard Conformance (no change for plugin writers)
// 20180525: AVS_UNUSED define to supress parameter not used warnings
// 2020xxxx: AVS_WINDOWS and AVS_POSIX option see avs/config.h
// 20200305: ScriptEnvironment::VSprintf parameter (void *) changed back to va_list
// 20200330: removed __stdcall from variadic argument functions (Sprintf)
//           (remove test SIZETMOD define for clarity)
//           Integrate Avisynth Neo structures and interface, PFunction, PDevice
// 20200501: frame property support (NewVideoFrameP and other helpers) to legacy IScriptEnvironment.
//           move some former IScriptEnvironment2 functions to IScriptEnvironment:
//           GetEnvProperty (system prop), Allocate, Free (buffer pool)
//           GetVarTry, GetVarBool/Int/String/Double/Long
//           Invoke2, Invoke3, InvokeTry, Invoke2Try, Invoke3Try
//           Interface Version to 8 (classic 2.6 = 6)
// 20200527  Add IScriptEnvironment_Avs25, used internally
// 20200607  AVS frame property enums to match existing Avisynth enum style
// 202112xx  V9-MakePropertyWritable, IsPropertyWritable
// 2023      V10
//           prop_src parameter made as const in NewVideoFrameP (non-breaking cosmetics)
//           Add all enums of public C++ API a name
//           Add DEFAULT_PLANE as 0 to AvsPlane enum
//           Made `VideoFrameBuffer` destructor public
//           Introduce pixel_type to VideoFrame struct
//           VideoFrame::GetPixelType,VideoFrame::AmendPixelType
//           AVSValue::GetType
//           Add enum AvsChannelMask::MASK_SPEAKER_xxx, AvsImageTypeFlags::IT_SPEAKER_xxx
//           Audio channel mask support for VideoInfo: 
//           Use 20 bits in VideoInfo::image_type for channel mask mapping
//           IsChannelMaskKnown, SetChannelMask, GetChannelMask in VideoInfo
// 20250214  V11
//           64 bit data types in AVSValue: double and long (int64_t), also for 32 bit Avisynth!
//           changed: AVSValue::IsFloat true for any 32/64 bit floating point or integer types
//           changed: AVSValue::IsInt true for any 32/64 bit integer types
//           new: AVSValue::IsFloatfStrict: returns true only if AVSValue is strictly 32 bit float
//           new: AVSValue::IsLongStrict : returns true only if AVSValue is strictly 64 bit integer
//           new: AVSValue::AsLong  : returns int64_t
//           new: AVSValue::AsLong(int64_t def)
//           (AsFloat returned double --> no AsDouble needed)
//           new AVSValue constructors for 64 bit types
//           Simplify this header, remove internally used IScriptEnvironment_Avs25 from here
//           Frame property changes backported from VapourSynth API4
//           - New propGetIntSaturated and propGetFloatSaturated
//           - New enum: AVSPropDataTypeHint (VSAPI4: VSDataTypeHint)
//           - New propGetDataTypeHint (VSAPI4: mapGetDataTypeHint)
//           - New propSetDataH, like propSetData but with optional data type hint (byte/string)
//             (VSAPI4: mapSetData, our propSetData became VSAPI4: mapSetData3)
// 20250415  V11.1 Fix AVS_Value 64 bit data member declaration for 64-bit non Intel (other than X86_X64) systems.
// 20250601  V12 Global lock aquire and release: AcquireGlobalLock, ReleaseGlobalLock
//               New ApplyMessageEx
// 20251127  V12 CACHE_INFORM_NUM_THREADS CachePolicyHint enum to inform the filter about the number of threads by SetCacheHints
//               New env property AEP_CACHESIZE_L2
// 20251202      GetCPUFlagsEx returning full 64 bit flags, new AVX-512 group flags, ARM64 CPU flags.
// 202608xx  V13 New pixel formats: YUV(A) 4:4:0, 4:1:1, 4:1:0 at all bit depths, YA (Y plus alpha)
//               CS_GENERIC_YUV440/411/410, CS_GENERIC_YA and CS_xxx constants
//               New VideoInfo::Is440, IsYA, Is410, Is411
// 20261018  V13.1 CACHE_USER_FORWARD_BEGIN..CACHE_USER_FORWARD_END CachePolicyHint range: passed upstream through
//               the core's cache/MT guard/Prefetch/OnCPU/OnCUDA wrappers (#521)
//               CS_xxx_CHROMA_PLACEMENT (AvsChromaPlacement) marked deprecated: never implemented, use _ChromaLocation
// 20261019  V14 AVSValue::AsFunction exported (was internal): get the PFunction of an 'n' type value
//               for Invoke3/Invoke3Try.
//               C API V14 additions in parallel (see avisynth_c.h)

// http://avisynth.nl

// This program is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.
//
// You should have received a copy of the GNU General Public License
// along with this program; if not, write to the Free Software
// Foundation, Inc., 675 Mass Ave, Cambridge, MA 02139, USA, or visit
// http://www.gnu.org/copyleft/gpl.html .
//
// Linking Avisynth statically or dynamically with other modules is making
// a combined work based on Avisynth.  Thus, the terms and conditions of
// the GNU General Public License cover the whole combination.
//
// As a special exception, the copyright holders of Avisynth give you
// permission to link Avisynth with independent modules that communicate
// with Avisynth solely through the interfaces defined in avisynth.h,
// regardless of the license terms of these independent modules, and to
// copy and distribute the resulting combined work under terms of your
// choice, provided that every copy of the combined work is accompanied
// by a complete copy of the source code of Avisynth (the version of
// Avisynth used to produce the combined work), being distributed under
// the terms of the GNU General Public License plus this exception.  An
// independent module is a module which is not derived from or based on
// Avisynth, such as 3rd-party filters, import and export plugins, or
// graphical user interfaces.
