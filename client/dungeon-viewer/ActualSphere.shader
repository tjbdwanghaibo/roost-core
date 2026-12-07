// Only a visualization of the server-specified sphere, never a Unity physics collider.
Shader "Dungeon/ActualSphere" {
 SubShader { Tags { "Queue"="Overlay" "RenderType"="Transparent" } Pass {
  Cull Back ZTest Always ZWrite Off Blend SrcAlpha OneMinusSrcAlpha
  CGPROGRAM
  #pragma vertex vert
  #pragma fragment frag
  #include "UnityCG.cginc"
  struct v2f { float4 pos:SV_POSITION; float3 spherePos:TEXCOORD0; float3 viewNormal:TEXCOORD1; };
  v2f vert(appdata_base v){v2f o;o.pos=UnityObjectToClipPos(v.vertex);o.spherePos=v.vertex.xyz;o.viewNormal=mul((float3x3)UNITY_MATRIX_IT_MV,v.normal);return o;}
  fixed4 frag(v2f i):SV_Target {float3 n=normalize(i.spherePos);float3 d=abs(n)/max(fwidth(n),0.00001);float ringMask=1-smoothstep(.6,1.55,min(d.x,min(d.y,d.z)));float rim=1-smoothstep(.1,.35,abs(normalize(i.viewNormal).z));return fixed4(1,.73,.13,.9*max(ringMask,rim)+.04);}
  ENDCG
 } }
}
