// Avisynth C Interface Version 0.20
// Copyright 2003 Kevin Atkinson

// Copyright 2020 AviSynth+ project
// Actual C Interface version follows the global Avisynth+ IF version numbers.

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
// Foundation, Inc., 51 Franklin Street, Fifth Floor, Boston,
// MA 02110-1301 USA, or visit
// http://www.gnu.org/copyleft/gpl.html .
//
// As a special exception, I give you permission to link to the
// Avisynth C interface with independent modules that communicate with
// the Avisynth C interface solely through the interfaces defined in
// avisynth_c.h, regardless of the license terms of these independent
// modules, and to copy and distribute the resulting combined work
// under terms of your choice, provided that every copy of the
// combined work is accompanied by a complete copy of the source code
// of the Avisynth C interface and Avisynth itself (with the version
// used to produce the combined work), being distributed under the
// terms of the GNU General Public License plus this exception.  An
// independent module is a module which is not derived from or based
// on Avisynth C Interface, such as 3rd-party filters, import and
// export plugins, or graphical user interfaces.

// NOTE: this is a partial update of the Avisynth C interface to recognize
// new color spaces and interface elements added in Avisynth 2.60 and AviSynth+.
// This interface is not 100% Avisynth+ CPP interface equivalent.

// 170103: added new CPU constants (FMA4, AVX512xx)
// 171102: define SIZETMOD. do not use yet, experimental. Offsets are size_t instead of int. Affects x64.
// 171106: avs_get_row_size calls into avs_get_row_size_p, instead of direct field access
// 171106: avs_get_height calls into avs_get_row_size_p, instead of direct field access
// 180524: AVSC_EXPORT to dllexport in capi.h for avisynth_c_plugin_init
// 180524: avs_is_same_colorspace VideoInfo parameters to const
// 181230: Readability: functions regrouped to mix less AVSC_API and AVSC_INLINE, put together Avisynth+ specific stuff
// 181230: use #ifndef AVSC_NO_DECLSPEC for AVSC_INLINE functions which are calling API functions
// 181230: comments on avs_load_library (helper for loading API entries dynamically into a struct using AVSC_NO_DECLSPEC define)
// 181230: define alias AVS_FRAME_ALIGN as FRAME_ALIGN
// 181230: remove unused form of avs_get_rowsize and avs_get_height (kept earlier for reference)
// 190104: avs_load_library: smart fallback mechanism for Avisynth+ specific functions:
//         if they are not loadable, they will work in a classic Avisynth compatible mode
//         Example#1: e.g. avs_is_444 will call the existing avs_is_yv24 instead
//         Example#2: avs_bits_per_component will return 8 for all colorspaces (Classic Avisynth supports only 8 bits/pixel)
//         Thus the Avisynth+ specific API functions are safely callable even when connected to classic Avisynth DLL
// 2002xx  non-Windows friendly additions
// 200305  avs_vsprintf parameter type change: (void *) to va_list
// 200330: (remove test SIZETMOD define for clarity)
// 200513: user must use explicite #define AVS26_FALLBACK_SIMULATION for having fallback helpers in dynamic loaded library section
// 200513: Follow AviSynth+ V8 interface additions
//         AVS_VideoFrame struct extended with placeholder for frame property pointer
//         avs_subframe_planar_a
//         avs_copy_frame_props
//         avs_get_frame_props_ro, avs_get_frame_props_rw
//         avs_prop_num_keys, avs_prop_get_key, avs_prop_num_elements, avs_prop_get_type, avs_prop_get_data_size
//         avs_prop_get_int, avs_prop_get_float, avs_prop_get_data, avs_prop_get_clip, avs_prop_get_frame, avs_prop_get_int_array, avs_prop_get_float_array
//         avs_prop_set_int, avs_prop_set_float, avs_prop_set_data, avs_prop_set_clip, avs_prop_set_frame, avs_prop_set_int_array, avs_prop_set_float_array
//         avs_prop_delete_key, avs_clear_map
//         avs_new_video_frame_p, avs_new_video_frame_p_a
//         avs_get_env_property (internal system properties), AVS_AEP_xxx (AvsEnvProperty) enums
//         avs_get_var_try, avs_get_var_bool, avs_get_var_int, avs_get_var_double, avs_get_var_string, avs_get_var_long
//         avs_pool_allocate, avs_pool_free
// 2021:   Follow AviSynth+ V9 interface additions
//         avs_is_property_writable, avs_make_property_writable
//         Add enum AVISYNTHPLUS_INTERFACE_BUGFIX_VERSION (AVISYNTH_INTERFACE_VERSION still exists)
//         Add enum AVS_AEP_HOST_SYSTEM_ENDIANNESS to system property request types (avs_get_env_property)
//         Add enums AVS_AEP_INTERFACE_VERSION and AVS_AEP_INTERFACE_BUGFIX for direct interface version system property request types (avs_get_env_property)
//         Bugfix 9.1: fix avs_prop_get_data
// 2023:   Follow AviSynth+ V10 interface additions
//         Add enum AVS_DEFAULT_PLANE (as 0) to plane constants 
//         prop_src argument now const in avs_new_video_frame_p and avs_new_video_frame_p_a (no change in use)
//         Add pixel_type to struct AVS_VideoFrame
//         Add avs_video_frame_get_pixel_type and avs_video_frame_amend_pixel_type for getting and setting AVS_VideoFrame pixel_type
//         Additional AviSynth+ V10 interface additions:
//         Add enum AVS_SPEAKER_xxx, AVS_IT_SPEAKER_xxx
//         Audio channel mask support API: avs_is_channel_mask_known, avs_set_channel_mask, avs_get_channel_mask

// 2025    Follow AviSynth+ V11 interface additions (AVSValue new 64-bit types); 
//         Setters are all accept AVS_Value by reference, like avs_set_to_clip did so far. (unlike avs_new_xxx inline helpers, which returns AVS_Value directly)
//         - avs_val_defined = avs_defined
//         - avs_val_is_xxx = avs_is_xxx (bool, clip, int, long_strict, string, float_strict, float, error, array)
//         - avs_set_to_xxx ~avs_new_value_xxx (bool, clip, int, long, string, float, double, error, array)
//         - avs_set_to_void = AVS_void constant direct assignment
//         - avs_get_as_xxx = avs_as_xxx   (bool, clip, int, long, string, float, error, array)
//         - avs_get_array_size = avs_array_size
//         - avs_get_array_elt = avs_array_elt
//         Including:
//         Modified INLINE typecheck and getter helpers for 64-bit data type awareness:
//         - avs_is_int, avs_is_float
//         - avs_as_int, avs_as_float
//         Strict type checkers
//         - avs_val_is_long_strict, avs_val_is_floatf_strict
//         New INLINE getter helpers for 64-bit data (prefer using API calls):
//         - avs_as_long
//         New optional plugin entry point: avisynth_c_plugin_init2
//         - A C plugin signals to AviSynth that it is V11 interface (64-bit data) ready by implementing avisynth_c_plugin_init2 as well.
//           avisynth_c_plugin_init2 has the same signature as avisynth_c_plugin_init and can
//           simply call forward to the old avisynth_c_plugin_init entry point. Both entry points can be implemented; 
//           AviSynth+ will first check avisynth_c_plugin_init2, then avisynth_c_plugin_init.
//           Don't forget to add a new 
//             avisynth_c_plugin_init2@4 = _avisynth_c_plugin_init2@4
//           line to your existing .def file on Win32.
//         Deprecated inline helper functions, which in turn would call API.
//         - avs_get_pitch => avs_get_pitch_p(p, AVS_DEFAULT_PLANE)
//           avs_get_row_size => avs_get_row_size_p(p, AVS_DEFAULT_PLANE)
//           avs_get_height => avs_get_height_p(p, AVS_DEFAULT_PLANE)
//           avs_get_read_ptr => avs_get_read_ptr_p(p, AVS_DEFAULT_PLANE)
//           avs_get_write_ptr => vs_get_write_ptr_p(p, AVS_DEFAULT_PLANE)
//           avs_release_frame => avs_release_video_frame
//           avs_copy_frame => avs_copy_video_frame
//         - Use #define AVSC_ALLOW_DEPRECATED if they still need for you, 
//           but better fix your code: use the recommended replacements.
//         Intentionally renamed AVS_VideoFrame internal fields, direct access was always prohibited, next API will remove the access.
//         Add missing AVS_MT_xxxx mode constants to header like c++ header enum MtMode
//         Add AVS_PROPDATATYPEHINT_xxx for AVSPropDataTypeHint
//         New avs_prop_get_int_saturated and avs_prop_get_float_saturated
//         New avs_prop_get_data_type_hint
//         New avs_prop_set_data_h
//         New avs_add_func_r: alternative avs_add_func which returns the result in a byref parameter
//         New AVS_ApplyFuncR type
// 20250415 V11.1 Fix AVS_Value 64 bit data member declaration for 64-bit non Intel (other than X86_X64) systems.
// 20250601 V12 Global lock acquire and release: avs_acquire_global_lock, avs_release_global_lock
// 20251127 V12 AVS_CACHE_INFORM_NUM_THREADS constant to inform the filter about the number of threads by avs_set_cache_hints
//              Add const AVS_AEP_CACHESIZE_L2 for avs_get_env_property level 2 cache size query,
// 20251202     Add avs_get_cpu_flags_ex returning full 64 bit flags, new AVX-512 group flags, ARM64 CPU flags.
// 202608xx V13 New pixel formats: YUV(A) 4:4:0, 4:1:1, 4:1:0 at all bit depths, YA (Y plus alpha)
//              AVS_CS_GENERIC_YUV440/411/410, AVS_CS_GENERIC_YA and AVS_CS_xxx constants
//              New avs_is_440, avs_is_ya, avs_is_410, avs_is_411
// 202610xx V13.1 AVS_CACHE_USER_FORWARD_BEGIN..AVS_CACHE_USER_FORWARD_END cache hint range: passed upstream through
//              the core's cache/MT guard/Prefetch/OnCPU/OnCUDA wrappers (#521)
// 20261018 V14 Bring to the level of C++ interface:
//              function type support: avs_val_is_function, avs_invoke3, avs_invoke3_try
//              New avs_val_get_type, returns AVS_VALUE_TYPE_xxx (like C++ AVSValue::GetType)
//              New avs_invoke_try, avs_invoke2, avs_invoke2_try (like C++ InvokeTry, Invoke2, Invoke2Try)
//              Add AVS_CS_RGBP8 and AVS_CS_RGBAP8 aliases (like C++ CS_RGBP8, CS_RGBAP8)
//              Add AVS_VALUE_TYPE_xxx constants for AVS_Value type (like C++ AvsValueType), plus C-only AVS_VALUE_TYPE_ERROR
//              New avs_create_map, avs_free_map: standalone property map (like C++ createMap, freeMap)
//              New avs_apply_message: write a text message onto a frame (like C++ ApplyMessage)
//              Fix avs_prop_get_xxx: NULL error pointer no longer terminates the process;
//              Fix avs_prop_get_clip: now returns a valid AVS_Clip;
//              Fix avs_prop_get_clip/frame set *error
//              Dynamic loader moved out to avisynth_c_loader.h: all platforms, all API functions (missing ones NULL),
//              avs_load_library(path), avs_library_interface_version. Removed the Windows-only avs_load_library,
//              AVS26_FALLBACK_SIMULATION and EXTERNAL_AVS_C_API_LOADER from avisynth_c.h.

// Notes.
// Choose either method:
// By loading avisynth.dll/.so/.dylib dynamically, AviSynth versions with different API level can be supported.
// - Use #define AVSC_NO_DECLSPEC for function pointer definitions only: each AVSC_API(ret, name)
//   becomes a function pointer type name_func instead of a declaration.
// - Load the library dynamically and get the necessary API functions as needed.
//   avisynth_c_loader.h is a ready loader for all platforms: it fills a struct with every API function.
// - Earlier AviSynth versions may contain fewer API functions.
//   By detecting the loaded AviSynth/interface version, it's the caller's responsibility
//   to call only those API functions which have valid function pointers and are documented to work.
//   E.g., you should only use frame property-related functions when the interface version is >= 9.
//   (avs_library_interface_version in avisynth_c_loader.h, or see avs_check_version and avs_get_env_property)
// - The AVSC_INLINE helpers which call into the API are not defined with AVSC_NO_DECLSPEC.
// For linking avisynth.lib/libavisynth directly to your module:
// - Leave AVSC_NO_DECLSPEC undefined.
// - Link the provided .lib to your module.
// - Your plugin/software won't work with older AviSynth instances if it uses newer API functions.
//   The plugin DLL won't load due to dependency issues. (On Windows: platform returned code 127)
//
// API functions fixed later than they appeared.
// An entry existing in an older AviSynth DLL does not mean it works there.
// Check the interface version (and bugfix version, avs_get_env_property with
// AVS_AEP_INTERFACE_VERSION/AVS_AEP_INTERFACE_BUGFIX, V9+) before relying on these,
// or avoid the problematic use on older versions:
// - V9 (3.7.1): avs_copy_frame_props, avs_get_frame_props_ro, avs_get_frame_props_rw, avs_prop_set_frame
//   crashed in V8 (3.6.x, 3.7.0). Thus no frame property access through the C API before V9.
// - V9 (3.7.2): Win32 only: V8 functions were exported with decorated names (_avs_get_frame_props_ro@8),
//   dynamic loading by plain name failed with 3.7.1.
// - V9.1: avs_new_video_frame_p, avs_new_video_frame_p_a crashed with a non-NULL prop_src.
// - V9.1: avs_prop_get_data fixed.
// - V9.2: C filters: an error from the child clip (fi->child->error) was not passed on (undefined behavior).
// - V14 (3.7.6): avs_prop_get_xxx with a NULL error pointer terminated the process on a failed read
//   (missing key, wrong type, index). Before V14 always pass a non-NULL error pointer.
// - V14: avs_prop_get_clip returned an invalid AVS_Clip, crash on its first use. Do not use it before V14.
// - V14: avs_prop_get_clip, avs_prop_get_frame did not set *error in V11 (3.7.4, 3.7.5), it was always 0.
//   Check the returned pointer for NULL as well.
// - V14: C filters registered as AVS_MT_NICE_FILTER: concurrent calls on the same instance shared the
//   error fields, an error could be lost or reported for another frame (#519).
// - V14: avs_set_to_array with a NULL src and nonzero size: before V14 do not call it this way.
