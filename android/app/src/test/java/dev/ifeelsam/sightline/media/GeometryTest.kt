package dev.ifeelsam.sightline.media

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class GeometryTest {
    @Test fun pointsFollowTheTurn() {
        // A sensor mounted at 90: the top left of the upright picture is the sensor's bottom left.
        assertEquals(0f to 1f, Geometry.toSensor(0f, 0f, 90))
        assertEquals(0f to 0f, Geometry.toSensor(1f, 0f, 90))
        assertEquals(1f to 0f, Geometry.toSensor(0f, 0f, 270))
        assertEquals(1f to 1f, Geometry.toSensor(0f, 0f, 180))
        assertEquals(.2f to .7f, Geometry.toSensor(.2f, .7f, 360))
    }

    @Test fun snapsWithoutFlickering() {
        assertEquals(0, Geometry.snap(50, 0))
        assertEquals(90, Geometry.snap(61, 0))
        assertEquals(90, Geometry.snap(40, 90))
        assertEquals(0, Geometry.snap(29, 90))
        assertEquals(0, Geometry.snap(355, 0))
        assertEquals(0, Geometry.snap(359, 270))
        assertEquals(270, Geometry.snap(290, 0))
    }

    @Test fun landscapeDependsOnSensorAndHold() {
        assertFalse(Geometry.isLandscape(90, Geometry.turn(false, 0)))
        assertTrue(Geometry.isLandscape(90, Geometry.turn(false, 270)))
        assertTrue(Geometry.isLandscape(270, Geometry.turn(true, 90)))
        assertTrue(Geometry.isLandscape(0, 0))
        assertEquals(270, Geometry.turn(true, 90))
    }
}
