cmake_minimum_required(VERSION 3.16)
project(roost_navrecast LANGUAGES CXX)
if(NOT CMAKE_BUILD_TYPE AND NOT CMAKE_CONFIGURATION_TYPES)
  set(CMAKE_BUILD_TYPE Release CACHE STRING "Debug or Release" FORCE)
endif()
set(U ${CMAKE_CURRENT_SOURCE_DIR}/third_party/recastnavigation)
add_library(roost_recast STATIC
  ${U}/Recast/Source/Recast.cpp ${U}/Recast/Source/RecastAlloc.cpp
  ${U}/Recast/Source/RecastArea.cpp ${U}/Recast/Source/RecastAssert.cpp
  ${U}/Recast/Source/RecastContour.cpp ${U}/Recast/Source/RecastFilter.cpp
  ${U}/Recast/Source/RecastMesh.cpp ${U}/Recast/Source/RecastRasterization.cpp
  ${U}/Recast/Source/RecastRegion.cpp ${U}/Detour/Source/DetourAlloc.cpp
  ${U}/Detour/Source/DetourAssert.cpp ${U}/Detour/Source/DetourCommon.cpp
  ${U}/Detour/Source/DetourNavMesh.cpp ${U}/Detour/Source/DetourNavMeshBuilder.cpp)
target_include_directories(roost_recast PUBLIC ${U}/Recast/Include ${U}/Detour/Include)
add_executable(roost-navbake main.cpp bake.cpp asset.cpp)
target_compile_features(roost-navbake PRIVATE cxx_std_17)
set_target_properties(roost-navbake PROPERTIES CXX_EXTENSIONS OFF)
target_link_libraries(roost-navbake PRIVATE roost_recast)

include(CTest)
if(BUILD_TESTING)
  find_package(Python3 COMPONENTS Interpreter QUIET)
  if(Python3_Interpreter_FOUND)
    add_test(NAME navrecast.protocol COMMAND ${Python3_EXECUTABLE}
      ${CMAKE_CURRENT_SOURCE_DIR}/protocol_test.py $<TARGET_FILE:roost-navbake>)
  endif()
endif()
